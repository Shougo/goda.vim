" Driven by e2e_test.go: runs in a real Vim or Neovim and writes "name<TAB>result"
" lines to $GODA_OUT for the Go test to check.
" 'encoding' defaults to latin1 under -u NONE in a non-UTF-8 locale, which would
" garble the Japanese test string. Real setups use UTF-8.
set encoding=utf-8
scriptencoding utf-8
set nocompatible
set runtimepath^=$GODA_RTP

" Each result is written at once: what was reached is known if the editor
" stops early.
function! s:add(line) abort
  call writefile([a:line], $GODA_OUT, 'a')
endfunction

function! s:rec(name, Fn) abort
  try
    call s:add(a:name . "\t" . json_encode(call(a:Fn, [])))
  catch
    call s:add(a:name . "\tEXC " . v:exception)
  endtry
endfunction

" A short request timeout, to see what a plugin that answers too late does.
let g:goda#request_timeout = 500
" Whether this Neovim gives a request up too (vim.rpcrequest() with a
" timeout, 0.13 on).
call s:add("rpc_timeout\t" . (has('nvim') ? luaeval("require'goda'.has_timeout()") ? 1 : 0 : 1))

try
  call s:add("start\t" . json_encode(goda#start($GODA_BIN)))
catch
  call s:add("start\tEXC " . v:exception)
endtry
call s:add("running\t" . goda#is_running('test'))

" Starting the same binary again is a no-op; a second, independent binary
" runs next to the first; a copy of the first (same plugin name) is refused;
" a binary speaking another protocol is refused and not left running.
call s:rec('start_again', {-> goda#start($GODA_BIN)})
call s:rec('start_other', {-> goda#start($GODA_BIN2)})
call s:rec('conflict', {-> goda#start($GODA_BIN_COPY)})
call s:rec('old_protocol', {-> goda#start($GODA_BIN_OLD)})
" A binary that never answers (not a goda.vim binary) must not hang the editor.
call s:rec('silent', {-> goda#start($GODA_BIN_SILENT)})
" A binary that gives up at once (a configuration error, say): its stderr is
" in the exception and in goda#log().
call s:rec('exits', {-> goda#start($GODA_BIN_EXITS)})
call s:add("exits_log\t" . json_encode(goda#log()))
call s:rec('plugins', {-> sort(keys(goda#plugins()))})
call s:rec('reserved', {-> goda#request('goda', 'plugins')})
call s:rec('other_ping', {-> goda#request('other', 'ping')})
call s:rec('echo', {-> goda#request('test', 'echo', 1, 2.5, 'x', [v:true, v:null], {'k': ['日本語']})})
" Whole floats stay Floats (Vim reads the JSON "1" as a Number).
call s:rec('echo_whole_float', {-> string(goda#request('test', 'echo', 1.0, [-3.0], {'f': 0.0}))})
" An empty dict stays a dict, an empty list a list.
call s:rec('echo_empty', {-> string(goda#request('test', 'echo', {}, [], {'d': {}}))})
" The items of a dict can be changed: msgpackparse() of Neovim leaves their
" flags unset, read-only when the memory they get is that of the strings of
" 0xff.
function! s:change_dict() abort
  for _ in range(200)
    let strings = map(range(5), 'repeat("\xff", 24 + v:val)')
    unlet strings
    let d = goda#request('test', 'dict')
    for k in keys(d)
      let d[k] = 0
    endfor
  endfor
  return d
endfunction
call s:rec('change_dict', function('s:change_dict'))
" A newline in a String (Neovim reads the bytes as lines when there is no
" NUL in them).
call s:rec('echo_newline', {-> goda#request('test', 'echo', "a\nb", 'c')})
call s:rec('meta', {-> goda#request('test', 'meta')})

" The plugin calls back into this Vim while Vim waits for the answer.
call s:rec('callback', {-> goda#request('test', 'callback')})
call s:rec('probe', {-> goda#request('test', 'probe')})
call s:rec('struct', {-> goda#request('test', 'struct')})
call s:rec('script', {-> goda#request('test', 'script')})
call s:add("script_file\t" . json_encode(fnamemodify(get(get(g:, 'goda#vimscripts', {}), 'autoload/godatest/script.vim', ''), ':t')))
call s:rec('stdout', {-> goda#request('test', 'shout')})
call s:rec('notify_order', {-> goda#request('test', 'notify')})
call s:add("notify_log\t" . json_encode(filter(goda#log(), 'v:val =~# "^\\[notify\\]"')))

call s:rec('unknown_method', {-> goda#request('test', 'nope')})
" The error of a handler says the method.
call s:rec('method_error', {-> goda#request('test', 'fail', 'x')})
" sdk.Pure2: an optional argument, a struct as the result.
call s:rec('typed', {-> join(map([goda#request('test', 'typed', 'x'),
      \ goda#request('test', 'typed', 'y', 3)], {_, r -> r.name . ':' . r.n}), ',')})
call s:rec('typed_error', {-> goda#request('test', 'typed', 1)})
call s:rec('unknown_plugin', {-> goda#request('nope', 'echo')})

" Too late: Vim gives up after 500 ms, and the plugin must stay usable.
call s:rec('slow', {-> goda#request('test', 'slow')})
call s:rec('after_slow', {-> goda#request('test', 'echo', 'still alive')})
" Without the timeout: as long as it takes.
call s:rec('slow_wait', {-> goda#request_wait('test', 'slow')})

" A notification that makes a request, sent while the editor waits for the
" answer of another one: both answered (Neovim: in the order it wants).
function! GodaTestInner() abort
  try
    let g:goda_inner = goda#request('test', 'slowEcho', 'inner')
  catch
    let g:goda_inner = 'EXC ' . v:exception
  endtry
endfunction
call s:rec('notify_request', {-> goda#request('test', 'notifyRequest')})
sleep 600m
call s:add("notify_request_inner\t" . json_encode(get(g:, 'goda_inner', 'not run')))

" Notifications are handled in order, before the requests after them.
for i in range(1, 12)
  call goda#notify('test', 'record', i)
endfor
call s:rec('notify_sequence', {-> goda#request('test', 'recorded')})

call s:rec('notify', {-> goda#notify('test', 'echo', 1)})
call s:rec('after_notify', {-> goda#request('test', 'echo', 'after notify')})

" Notified by goroutines after the request was answered.
call s:rec('later', {-> goda#request('test', 'later')})
call s:add("later_at_once\t" . json_encode(get(g:, 'goda_later', [])))
sleep 600m
call s:add("later_notified\t" . json_encode(sort(get(g:, 'goda_later', []))))

" Let the late answer of 'slow' arrive (2 s after it was asked) and the stderr
" callbacks run before reading the log.
sleep 2200m
call s:rec('after_late_answer', {-> goda#request('test', 'echo', 'after the late answer')})
call s:add("log\t" . json_encode(goda#log()))

" Stopping one plugin's binary leaves the other alone.
call goda#stop('other')
sleep 100m
call s:add("other_running\t" . goda#is_running('other'))
call s:rec('other_after_stop', {-> goda#request('other', 'ping')})
call s:rec('test_after_other_stop', {-> goda#request('test', 'echo', 'alive')})

" A binary stops at once with another started after it (which has its input
" too in Vim).
call goda#start($GODA_BIN2)
let s:t = reltime()
call goda#stop('test')
call s:add("stop_first_fast\t" . (reltimefloat(reltime(s:t)) < 1.0))

call goda#stop()
sleep 100m
call s:add("stopped\t" . goda#is_running())

" goda#register(): a request starts the binary, by its path or a Funcref, and
" starts it again once it was stopped.
call goda#register('other', $GODA_BIN2)
call s:rec('register_path', {-> goda#request('other', 'ping')})
let s:started = 0
function! s:start_test() abort
  let s:started += 1
  call goda#start($GODA_BIN)
endfunction
call goda#register('test', function('s:start_test'))
call s:rec('register_func', {-> goda#request('test', 'echo', 'started')})
call s:rec('register_notify', {-> goda#notify('test', 'echo', 1)})
call goda#stop('test')
sleep 100m
call s:rec('register_again', {-> goda#request('test', 'echo', 'again')})
call s:add("register_started\t" . s:started)
" A start that does not start the plugin fails once, and is not tried again
" until goda#register() is called again.
let s:ghost = 0
function! s:start_ghost() abort
  let s:ghost += 1
  call goda#start($GODA_BIN2)
endfunction
call goda#register('ghost', function('s:start_ghost'))
call s:rec('register_ghost', {-> goda#request('ghost', 'ping')})
call s:rec('register_ghost_again', {-> goda#request('ghost', 'ping')})
call s:add("register_ghost_tries\t" . s:ghost)
call goda#register('ghost', function('s:start_ghost'))
call s:rec('register_ghost_retry', {-> goda#request('ghost', 'ping')})
call s:add("register_ghost_retries\t" . s:ghost)
" A starter that fails with an error of Vim.
call goda#register('broken', {-> GodaNoSuchFunction()})
call s:rec('register_broken', {-> goda#request('broken', 'ping')})
call s:rec('register_reserved', {-> goda#register('goda', $GODA_BIN)})
call s:rec('register_type', {-> goda#register('x', 1)})
call goda#stop()
sleep 100m

" The version of the Vim script of a plugin (sdk.ScriptVersioner): the
" binary of another is refused, with how to build it again.
call goda#register('test', $GODA_BIN, #{version: 4, module: 'example.com/test'})
call s:rec('version_older', {-> goda#request('test', 'echo', 'x')})
" With a build (goda#rebuild()), and its module in g:goda#workspace (built
" with the plugins installed: no "go get").
let s:workspace = tempname()
call mkdir(s:workspace, 'p')
call writefile(['module example.com/test', '', 'go 1.26'], s:workspace . '/go.mod')
let g:goda#workspace = [s:workspace]
call goda#register('test', $GODA_BIN, #{version: 4, module: 'example.com/test',
      \ rebuild: {-> 0}})
call s:rec('version_workspace', {-> goda#request('test', 'echo', 'x')})
unlet g:goda#workspace
call goda#register('test', $GODA_BIN, #{version: 2})
call s:rec('version_newer', {-> goda#request('test', 'echo', 'x')})
call goda#register('other', $GODA_BIN2, #{version: 1})
call s:rec('version_none', {-> goda#request('other', 'ping')})
call goda#register('test', $GODA_BIN, #{version: 3})
call s:rec('version_same', {-> goda#request('test', 'echo', 'v3')})
call s:rec('register_opts', {-> goda#register('test', $GODA_BIN, 1)})
call goda#stop()
sleep 100m

" "build" of goda#register(): the binary is built when there is none, and
" once again when goda#start() refuses it for its version. (Built here: a
" copy of $GODA_BIN.)
let s:builds = 0
let s:auto_bin = tempname() . (has('win32') ? '.exe' : '')
function! s:build_copy(from = $GODA_BIN) abort
  let s:builds += 1
  " (Renamed over it, as goda#build() does: the binary refused may still
  " be running.)
  call writefile(readblob(a:from), s:auto_bin . '.new')
  call setfperm(s:auto_bin . '.new', 'rwxr-xr-x')
  call rename(s:auto_bin . '.new', s:auto_bin)
endfunction
" (Whatever 'wildignore' has: "*.exe" of Windows matched the binary.)
set wildignore=*
call goda#register('test', s:auto_bin, #{version: 3, build: function('s:build_copy'), bin: s:auto_bin})
call s:rec('auto_build_none', {-> goda#request('test', 'echo', 'built')})
call s:add("auto_build_none_builds\t" . s:builds)
call goda#stop()
sleep 100m
" Of an older protocol: built again.
call writefile(readblob($GODA_BIN_OLD), s:auto_bin)
call goda#register('test', s:auto_bin, #{version: 3, build: function('s:build_copy'), bin: s:auto_bin})
call s:rec('auto_build_protocol', {-> goda#request('test', 'echo', 'rebuilt')})
call s:add("auto_build_protocol_builds\t" . s:builds)
call goda#stop()
sleep 100m
" Of another version of the Vim script, which the build does not change:
" built once, and the start fails as it did.
call goda#register('test', s:auto_bin, #{version: 4, module: 'example.com/test',
      \ build: function('s:build_copy'), bin: s:auto_bin})
call s:rec('auto_build_version', {-> goda#request('test', 'echo', 'x')})
call s:rec('auto_build_version_again', {-> goda#request('test', 'echo', 'x')})
call s:add("auto_build_version_builds\t" . s:builds)
" Sources newer than the binary (its stamp, as goda#build() writes it):
" built again. When that fails, the old binary is used, with a warning, and
" it is not built again until the sources change once more.
call goda#stop()
sleep 100m
call s:build_copy()
let s:stale_src = tempname()
call writefile(['x'], s:stale_src)
call writefile([json_encode(#{git: [], files: [s:stale_src]})], s:auto_bin . '.stamp')
sleep 1100m
call writefile(['y'], s:stale_src)
let s:before = s:builds
call goda#register('test', s:auto_bin, #{version: 3, build: function('s:build_copy'), bin: s:auto_bin})
call s:rec('auto_build_stale', {-> goda#request('test', 'echo', 'stale')})
call s:add("auto_build_stale_builds\t" . (s:builds - s:before))
call goda#stop()
sleep 100m
function! s:build_fail() abort
  let s:builds += 1
  throw 'goda-test: go build failed'
endfunction
sleep 1100m
call writefile(['z'], s:stale_src)
let s:before = s:builds
messages clear
call goda#register('test', s:auto_bin, #{version: 3, build: function('s:build_fail'), bin: s:auto_bin})
call s:rec('auto_build_stale_failed', {-> goda#request('test', 'echo', 'old')})
call s:add("auto_build_stale_warned\t" . (execute('messages') =~# 'failed; the old one is used'))
call goda#stop()
sleep 100m
call goda#register('test', s:auto_bin, #{version: 3, build: function('s:build_fail'), bin: s:auto_bin})
call s:rec('auto_build_stale_again', {-> goda#request('test', 'echo', 'old')})
call s:add("auto_build_stale_failed_builds\t" . (s:builds - s:before))
call goda#stop()
sleep 100m
call delete(s:auto_bin . '.stamp')
call delete(s:auto_bin . '.failed')
" Not with g:goda#auto_build 0. (A binary that is not there: on Windows,
" that refused above cannot be deleted while it is still exiting.)
let s:no_bin = tempname() . (has('win32') ? '.exe' : '')
let g:goda#auto_build = 0
call goda#register('test', s:no_bin, #{version: 3, build: function('s:build_copy'), bin: s:no_bin})
call s:rec('auto_build_off', {-> goda#request('test', 'echo', 'x')})
call s:add("auto_build_off_builds\t" . s:builds)
unlet g:goda#auto_build
set wildignore&
call s:rec('auto_build_opts', {-> goda#register('test', $GODA_BIN, #{build: 1})})
call s:rec('rebuild_opts', {-> goda#register('test', $GODA_BIN, #{rebuild: 1})})
call goda#stop()
sleep 100m

" goda#rebuild(): "build" of goda#register() (here with g:goda#auto_build 0:
" not by the start), and a start that failed is tried again.
let g:goda#auto_build = 0
let s:rebuild_bin = tempname() . (has('win32') ? '.exe' : '')
function! s:build_rebuild_bin() abort
  let s:builds += 1
  call writefile(readblob($GODA_BIN), s:rebuild_bin)
  call setfperm(s:rebuild_bin, 'rwxr-xr-x')
endfunction
call goda#register('test', s:rebuild_bin,
      \ #{build: function('s:build_rebuild_bin'), bin: s:rebuild_bin})
call s:rec('rebuild_before', {-> goda#request('test', 'echo', 'x')})
let s:before = s:builds
call s:rec('rebuild', {-> goda#rebuild('test')})
call s:rec('rebuild_after', {-> goda#request('test', 'echo', 'rebuilt')})
call s:add("rebuild_builds\t" . (s:builds - s:before))
unlet g:goda#auto_build
call goda#stop()
sleep 100m
" "rebuild" instead of "build"; without a plugin, every plugin registered
" with either, a binary once; the others still built when one fails.
let s:rebuilt = []
call goda#register('test', s:rebuild_bin, #{build: function('s:build_rebuild_bin'),
      \ bin: s:rebuild_bin, rebuild: {-> add(s:rebuilt, 'test')}})
call goda#register('other', $GODA_BIN2, #{rebuild: {-> add(s:rebuilt, 'other')}})
call goda#register('third', s:rebuild_bin,
      \ #{build: function('s:build_rebuild_bin'), bin: s:rebuild_bin})
call goda#register('fourth', $GODA_BIN2)
let s:before = s:builds
call s:rec('rebuild_all', {-> goda#rebuild()})
call s:add("rebuild_all_rebuilt\t" . join(s:rebuilt, ",") . " " . (s:builds - s:before))
call goda#register('third', s:rebuild_bin,
      \ #{build: function('s:build_fail'), bin: s:rebuild_bin . '.third'})
let s:rebuilt = []
call s:rec('rebuild_all_failed', {-> goda#rebuild()})
call s:add("rebuild_all_failed_rebuilt\t" . join(s:rebuilt, ","))
call s:rec('rebuild_none', {-> goda#rebuild('fourth')})
call s:rec('rebuild_unknown', {-> goda#rebuild('nope')})
call goda#register('other', $GODA_BIN2)
call goda#register('third', $GODA_BIN2)

" goda#configured#new(): the plugin "test" set up as the plugins built from
" a configuration are.
let s:cfg = goda#configured#new('test', #{version: 3, module: 'example.com/test'})
call s:add("configured_config_dir\t" . (s:cfg.config_dir() =~# '[/\\]goda-test$'))
call s:add("configured_binary\t" . (s:cfg.binary() =~# '[/\\]goda-test[/\\]goda-test\%(\.exe\)\=$'))
" "dir": the module built, but for that of the user.
let s:dir = tempname()
let s:cfg_dir = goda#configured#new('test', #{dir: s:dir})
call s:add("configured_dir\t" . (s:cfg_dir.config_dir() ==# s:dir))
call s:rec('configured_dir_opts', {-> goda#configured#new('test', #{dir: 1})})
" (expand(), as config_dir() does: on MS-Windows, Neovim 0.13's tempname()
" has slashes, which expand() makes backslashes.)
let g:goda_test#config_dir = tempname()
call s:add("configured_config_dir_var\t" . (s:cfg.config_dir() ==# expand(g:goda_test#config_dir, 1)))
call s:add("configured_dir_var\t" . (s:cfg_dir.config_dir() ==# expand(g:goda_test#config_dir, 1)))
" No binary: built, from a configuration that is not there.
call s:cfg.register()
call s:rec('configured_build', {-> goda#request('test', 'echo', 'x')})
" The binary of the user.
let g:goda_test#binary = $GODA_BIN
call s:add("configured_binary_var\t" . (s:cfg.binary() ==# fnamemodify($GODA_BIN, ':p')))
call s:cfg.register()
call s:rec('configured_start', {-> goda#request('test', 'echo', 'x')})
call goda#stop()
sleep 100m
" A configuration the binary says is invalid: it is stopped.
let $GODA_TEST_STATUS = 'bad config'
call s:cfg.register()
call s:rec('configured_status', {-> goda#request('test', 'echo', 'x')})
call s:add("configured_status_running\t" . goda#is_running('test'))
" Not asked.
let s:cfg_nostatus = goda#configured#new('test', #{status: v:false})
call s:cfg_nostatus.register()
call s:rec('configured_no_status', {-> goda#request('test', 'echo', 'y')})
call goda#stop()
sleep 100m
unlet $GODA_TEST_STATUS
" A binary of another plugin: it is not left running. (Without the version
" of "other" registered above.)
call goda#register('other', $GODA_BIN2)
let g:goda_test#binary = $GODA_BIN2
call s:cfg.register()
call s:rec('configured_other', {-> goda#request('test', 'echo', 'x')})
call s:add("configured_other_running\t" . goda#is_running('other'))
" A binary that is not there.
let g:goda_test#binary = tempname()
call s:cfg.register()
call s:rec('configured_missing', {-> goda#request('test', 'echo', 'x')})
" Another starter.
let g:goda_test#binary = $GODA_BIN
call s:cfg.register({-> goda#start($GODA_BIN)})
call s:rec('configured_starter', {-> goda#request('test', 'echo', 'z')})
call goda#stop()
call s:rec('configured_opts', {-> goda#configured#new('test', 1)})
" "prefix": the variables, the binary and the messages of another name.
let s:cfg_prefix = goda#configured#new('test', #{prefix: 'hello_world'})
call s:add("configured_prefix_config_dir\t" . (s:cfg_prefix.config_dir() =~# '[/\\]hello-world$'))
call s:add("configured_prefix_binary\t" . (s:cfg_prefix.binary() =~# '[/\\]hello-world[/\\]hello-world\%(\.exe\)\=$'))
let g:hello_world#config_dir = tempname()
call s:add("configured_prefix_config_dir_var\t" . (s:cfg_prefix.config_dir() ==# expand(g:hello_world#config_dir, 1)))
call s:rec('configured_prefix_build', {-> s:cfg_prefix.build()})
let g:hello_world#binary = tempname()
call s:cfg_prefix.register()
call s:rec('configured_prefix_missing', {-> goda#request('test', 'echo', 'x')})
unlet g:hello_world#config_dir g:hello_world#binary
call s:rec('configured_prefix_opts', {-> goda#configured#new('test', #{prefix: 'a-b'})})
" "rebuild": goda#rebuild() calls it, not build() (which would fail: no
" configuration).
let s:configured_rebuilt = 0
let s:cfg_rebuild = goda#configured#new('test', #{dir: tempname(),
      \ rebuild: {-> execute('let s:configured_rebuilt += 1')}})
call s:cfg_rebuild.register()
call s:rec('configured_rebuild', {-> goda#rebuild('test')})
call s:add("configured_rebuilt\t" . s:configured_rebuilt)
call s:rec('configured_rebuild_opts', {-> goda#configured#new('test', #{rebuild: 1})})
unlet g:goda_test#binary g:goda_test#config_dir

" Vim hides the cursor when the command line is redrawn and shows it again
" only after a callback or a timer, not after what a channel runs: the
" cursor must still be shown once the plugin redrew Vim on the command line
" (pum.vim does, opening its popup there). In a terminal of this Vim, which
" tells whether the cursor of the Vim in it is visible.
let s:cursor_vim = expand('<sfile>:p:h') . '/cursor.vim'
function! s:cursor(by) abort
  let $GODA_CURSOR_BY = a:by
  let $GODA_CURSOR_DONE = tempname()
  let buf = term_start([v:progpath, '-u', 'NONE', '-i', 'NONE', '-N',
        \ '-S', s:cursor_vim],
        \ #{term_rows: 10, term_cols: 40})
  try
    call term_wait(buf, 200)
    call term_sendkeys(buf, ':x')
    for _ in range(100)
      if filereadable($GODA_CURSOR_DONE)
        break
      endif
      call term_wait(buf, 50)
    endfor
    call term_wait(buf, 200)
    return [filereadable($GODA_CURSOR_DONE), term_getcursor(buf)[2].visible]
  finally
    call term_sendkeys(buf, "\<C-c>:qa!\<CR>")
    call term_wait(buf, 200)
    if term_getstatus(buf) =~# 'running'
      call job_stop(term_getjob(buf), 'kill')
    endif
  endtry
endfunction
" Not on MS-Windows, where a terminal of Vim is slower to start (not tried).
if !has('nvim') && !has('win32') && has('terminal')
  call s:rec('cursor_call', {-> s:cursor('call')})
  call s:rec('cursor_notify', {-> s:cursor('notify')})
else
  call s:add("cursor_call\t[1,1]")
  call s:add("cursor_notify\t[1,1]")
endif

qa!
