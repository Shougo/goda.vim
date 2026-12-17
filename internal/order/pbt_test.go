package order

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"go.ymotongpoo.com/pbt"
)

// deadlock is how long the functions may take before the test calls it a
// deadlock. A function takes at most a few hundred microseconds.
const deadlock = time.Second

// op is one message of the stream.
type op struct {
	notification bool
	// jitter is what the function does to move the timing: 0 nothing, 1-3
	// runtime.Gosched that many times, 4 a short sleep.
	jitter int
	// hold makes the function wait for every message after it to end.
	// Nothing comes after the messages it waits for, so nothing must wait
	// for it: a request, or a notification by a later request.
	hold bool
}

func (o op) String() string {
	s := "R"
	if o.notification {
		s = "N"
	}
	if o.hold {
		s += "h"
	}
	return s + fmt.Sprint(o.jitter)
}

func showOps(ops []op) string {
	var b strings.Builder
	for i, o := range ops {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(o.String())
	}
	return b.String()
}

// genOps is a stream of up to 12 messages. Only a request holds: the
// notifications after a holding notification would wait for it.
func genOps() pbt.Gen[[]op] {
	msg := pbt.Bind(pbt.Bool(), func(n bool) pbt.Gen[op] {
		return pbt.Bind(pbt.IntRange(0, 4), func(j int) pbt.Gen[op] {
			return pbt.Map(pbt.Bool(), func(h bool) op {
				return op{notification: n, jitter: j, hold: h && !n}
			})
		})
	})
	return pbt.SliceOfN(msg, 1, 12)
}

func shake(jitter int) {
	switch {
	case jitter == 4:
		time.Sleep(50 * time.Microsecond)
	case jitter > 0:
		for range jitter {
			runtime.Gosched()
		}
	}
}

// timeline records when each function starts and ends, as positions in
// one sequence of events.
type timeline struct {
	mu         sync.Mutex
	clock      int
	start, end []int // -1 while not yet
}

func newTimeline(n int) *timeline {
	tl := &timeline{start: make([]int, n), end: make([]int, n)}
	for i := range n {
		tl.start[i] = -1
		tl.end[i] = -1
	}
	return tl
}

func (tl *timeline) mark(at []int, i int) {
	tl.mu.Lock()
	at[i] = tl.clock
	tl.clock++
	tl.mu.Unlock()
}

// waitAll waits for each function to end, or fails the test case after
// deadlock.
func waitAll(t *pbt.T, done []chan struct{}, what func(int) string) {
	timeout := time.After(deadlock)
	for i, d := range done {
		select {
		case <-d:
		case <-timeout:
			t.Fatalf("deadlock: %s did not end", what(i))
		}
	}
}

// Notifications run one by one in the order they came, a request once the
// notifications before it have ended, and the requests side by side,
// whatever the order the goroutines start in and however long the
// functions take.
func TestPBTSequencer(t *testing.T) {
	pbt.Check(t, func(t *pbt.T) {
		ops := genOps().Draw(t, "ops")
		idx := make([]int, len(ops))
		for i := range idx {
			idx[i] = i
		}
		launch := pbt.Permutation(idx).Draw(t, "launch")
		t.Logf("ops: %s", showOps(ops))

		s := New()
		ctx := context.Background()
		tl := newTimeline(len(ops))
		done := make([]chan struct{}, len(ops))
		for i := range done {
			done[i] = make(chan struct{})
		}
		fs := make([]func(), len(ops))
		for i, o := range ops {
			body := func() {
				tl.mark(tl.start, i)
				shake(o.jitter)
				if o.hold {
					for _, d := range done[i+1:] {
						<-d
					}
				}
				tl.mark(tl.end, i)
			}
			if o.notification {
				fs[i] = s.Notification(ctx, body)
			} else {
				fs[i] = s.Request(ctx, body)
			}
		}
		for _, i := range launch {
			go func() {
				defer close(done[i])
				fs[i]()
			}()
			shake(ops[i].jitter % 2)
		}
		waitAll(t, done, func(i int) string {
			return fmt.Sprintf("message %d (%s)", i, ops[i])
		})

		tl.mu.Lock()
		defer tl.mu.Unlock()
		lastN := -1 // the last notification before i
		for i, o := range ops {
			if lastN >= 0 && tl.end[lastN] > tl.start[i] {
				t.Fatalf("message %d (%s) started at %d before notification %d ended at %d\nstart %v\nend   %v",
					i, o, tl.start[i], lastN, tl.end[lastN], tl.start, tl.end)
			}
			if o.notification {
				lastN = i
			}
		}
	}, pbt.Checks(2000))
}

// With ctx done, every function started ends, also those waiting for a
// notification that never runs or runs only after ctx is done.
func TestPBTSequencerCanceled(t *testing.T) {
	pbt.Check(t, func(t *pbt.T) {
		ops := genOps().Draw(t, "ops")
		// launched[i] says whether the function of message i is ever run.
		launched := pbt.SliceOfN(pbt.Bool(), len(ops), len(ops)).Draw(t, "launched")
		idx := make([]int, len(ops))
		for i := range idx {
			idx[i] = i
		}
		launch := pbt.Permutation(idx).Draw(t, "launch")
		// The functions launched before ctx is done.
		before := pbt.IntRange(0, len(ops)).Draw(t, "before")
		t.Logf("ops: %s", showOps(ops))
		t.Classify(blocked(ops, launched), "waits for a notification never run")

		s := New()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := make([]func(), len(ops))
		for i, o := range ops {
			body := func() {
				shake(o.jitter)
				if o.hold {
					// Ends only with ctx: the messages after it may never
					// run.
					<-ctx.Done()
				}
			}
			if o.notification {
				fs[i] = s.Notification(ctx, body)
			} else {
				fs[i] = s.Request(ctx, body)
			}
		}
		var done []chan struct{}
		var which []int
		start := func(i int) {
			d := make(chan struct{})
			done = append(done, d)
			which = append(which, i)
			go func() {
				defer close(d)
				fs[i]()
			}()
		}
		for k, i := range launch {
			if k == before {
				cancel()
			}
			if launched[i] {
				start(i)
			}
		}
		cancel()
		waitAll(t, done, func(k int) string {
			i := which[k]
			return fmt.Sprintf("message %d (%s)", i, ops[i])
		})
	}, pbt.Checks(2000))
}

// blocked reports whether a function run comes after a notification whose
// function is never run, and so ends only with ctx.
func blocked(ops []op, launched []bool) bool {
	lost := false
	for i, o := range ops {
		if launched[i] && lost {
			return true
		}
		if o.notification && !launched[i] {
			lost = true
		}
	}
	return false
}
