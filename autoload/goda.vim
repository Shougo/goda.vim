" goda.vim - Go based dark powered framework for Vim/Neovim
"
" Every plugin binary (built by the user, see README) is an independent
" process; any number of them can run side by side. A binary names the plugins
" it contains, and a request is routed to the binary that serves the plugin:
" goda#request('cmp', 'gather', {...}) goes to whichever binary contains 'cmp'.
"
" The editor picks the transport with --transport:
"
"   Neovim  jobstart({'rpc': v:true}), msgpack-rpc, rpcrequest()
"   Vim     job_start({'mode': 'json'}), JSON channel, ch_evalexpr()
"
" goda#request() and goda#notify() hide the difference. They start the binary
" of a plugin that is not running if goda#register() said how.

" Must equal sdk.Protocol in the Go module (a test checks it). Bumped only when
" an old binary and a new autoload can no longer work together.
let s:protocol = 1
let s:module = 'github.com/Shougo/goda.vim'

let s:instances = {}  " binary path -> instance
let s:routes = {}     " plugin name -> instance
let s:failed = {}     " binary path -> instance whose start failed (for goda#log())
let s:notify_errors = []  " errors of functions plugins called with Notify
let s:starters = {}   " plugin name -> binary path or Funcref (goda#register())
let s:start_failed = {}  " plugin name -> why its start by goda#register() failed
let s:builds = get(s:, 'builds', {})  " plugin name -> {build, bin} (goda#register())
let s:rebuilds = get(s:, 'rebuilds', {})  " plugin name -> Funcref (goda#register())
let s:prebuilds = get(s:, 'prebuilds', {})  " plugin name -> Funcref (goda#register())
let s:prebuilt = get(s:, 'prebuilt', {})  " binary path -> its build in the background
let s:background = get(s:, 'background', {})  " the run of goda#rebuild_async(), or {}
let s:mismatched = ''  " the binary goda#start() refused last for its versions
let s:starting = {}  " plugin names being started (a starter that asks for its plugin)
let s:script_versions = get(s:, 'script_versions', {})  " plugin name -> {version, module} (goda#register())
let s:stopping = 0   " goda#stop() is running
" An instance is {'bin', 'job' (Vim), 'chan' and 'job_id' (Neovim), 'log',
" 'plugins', 'status'}. status is the exit status once the process ended,
" v:null before.

" When the editor exits, the binaries are stopped as goda#stop() does, so
" that their plugins' Close runs on MS-Windows too (the editor itself would
" kill them).
augroup goda
  autocmd!
  autocmd VimLeavePre * call goda#stop()
augroup END

function! s:log_add(inst, lines) abort
  call extend(a:inst.log, filter(copy(a:lines), 'v:val !=# ""'))
  if len(a:inst.log) > 200
    call remove(a:inst.log, 0, len(a:inst.log) - 201)
  endif
endfunction

function! s:nvim_on_stderr(inst, job_id, data, event) abort
  call s:log_add(a:inst, a:data)
endfunction

function! s:nvim_on_exit(inst, job_id, code, event) abort
  let a:inst.chan = 0
  let a:inst.status = a:code
  call s:log_add(a:inst, ['goda: ' . a:inst.bin . ' exited with code ' . a:code])
endfunction

function! s:vim_on_stderr(inst, channel, msg) abort
  call s:log_add(a:inst, [a:msg])
endfunction

function! s:vim_on_exit(inst, job, status) abort
  if a:inst.job is a:job
    let a:inst.job = v:null
  endif
  let a:inst.status = a:status
  call s:log_add(a:inst, ['goda: ' . a:inst.bin . ' exited with status ' . a:status])
endfunction

function! s:alive(inst) abort
  if has('nvim')
    return a:inst.chan > 0
  endif
  return a:inst.job isnot v:null && job_status(a:inst.job) ==# 'run'
endfunction

" Stops the binary of INST.  With TIMEOUT (ms), it is first told to stop by
" closing its input: it calls its plugins' Close and exits, and is killed
" only if it is still running after TIMEOUT.  (On MS-Windows the editor
" stops a job by killing it, which leaves no time for Close.)
function! s:kill(inst, timeout = 0) abort
  if a:timeout > 0 && s:alive(a:inst)
    try
      if has('nvim')
        call chanclose(a:inst.chan, 'rpc')
      else
        call ch_close_in(a:inst.job)
        if !has('win32')
          " The binaries started later have the input of this one too (Vim
          " leaves its pipes open in the jobs): it may not see the end of
          " its input until they exit. SIGTERM stops it as well, after the
          " Close of its plugins (on MS-Windows, job_stop() kills it).
          call job_stop(a:inst.job, 'term')
        endif
      endif
      call s:wait_exit(a:inst, a:timeout)
    catch
      " Closed already: stopped below.
    endtry
  endif
  if has('nvim')
    if a:inst.chan > 0
      call jobstop(a:inst.chan)
      let a:inst.chan = 0
    endif
  elseif a:inst.job isnot v:null
    call job_stop(a:inst.job)
    let a:inst.job = v:null
  endif
endfunction

" Waits up to TIMEOUT ms for the process to end, and returns its exit status,
" or v:null when it is still running. Its stderr has been read by then.
function! s:wait_exit(inst, timeout) abort
  if has('nvim')
    " jobwait() also runs the on_stderr and on_exit callbacks.
    let r = jobwait([a:inst.job_id], a:timeout)[0]
    if r == -1
      return v:null
    endif
    return a:inst.status is v:null ? r : a:inst.status
  endif
  let waited = 0
  while a:inst.status is v:null && waited < a:timeout
    " job_status() notices the end and runs exit_cb; sleeping lets the
    " err_cb lines in.
    if a:inst.job isnot v:null && job_status(a:inst.job) !=# 'run'
      break
    endif
    sleep 10m
    let waited += 10
  endwhile
  if a:inst.job isnot v:null
    call job_status(a:inst.job)
  endif
  " The last stderr lines may still be on their way.
  sleep 20m
  return a:inst.status
endfunction

" Whether vim.rpcrequest() of this Neovim can time out (0.13 on): then a
" request is given up after g:goda#request_timeout, the handshake too.
function! s:nvim_timeout() abort
  if !exists('s:nvim_has_timeout')
    let s:nvim_has_timeout = v:lua.require'goda'.has_timeout()
  endif
  return s:nvim_has_timeout
endfunction

" A Neovim whose rpcrequest() cannot time out (before 0.13), where neither
" timers nor anything else runs while it waits: a binary that never answers
" the handshake (not a goda.vim binary at all, say) would hang Neovim for
" good. So there the handshake is first tried on a separate, plain job, where waiting can be
" bounded: the request is written with msgpackdump() and the answer read with
" msgpackparse(). Only a binary that answered is started again for real.
" Returns the answer [1, 1, error, result], or throws.
function! s:nvim_probe(inst) abort
  let st = {'data': [], 'log': [], 'status': v:null}
  let job = jobstart([a:inst.bin, '--transport=nvim'], {
        \ 'on_stdout': function('s:probe_on_stdout', [st]),
        \ 'on_stderr': function('s:probe_on_stderr', [st]),
        \ 'on_exit': function('s:probe_on_exit', [st]),
        \ })
  if job <= 0
    throw 'goda: failed to start ' . a:inst.bin
  endif
  call chansend(job, msgpackdump([[0, 1, 'goda.hello', []]], 'B'))
  let timeout = get(g:, 'goda#request_timeout', 10000)
  let start = reltime()
  let answer = v:null
  while 1
    call wait(10, function('s:probe_ready', [st]))
    let answer = s:probe_answer(st)
    if answer isnot v:null || st.status isnot v:null
          \ || reltimefloat(reltime(start)) * 1000 >= timeout
      break
    endif
  endwhile
  if answer isnot v:null
    call jobstop(job)
    return answer
  endif
  if st.status is v:null
    call jobstop(job)
    let a:inst.log = st.log
    let s:failed[a:inst.bin] = a:inst
    throw 'goda: ' . a:inst.bin . ' did not answer the handshake within ' . timeout . ' ms'
          \ . ' (g:goda#request_timeout). Is it a goda.vim plugin binary? If so, it was probably'
          \ . ' built with an older goda.vim module: ' . s:rebuild(keys(s:starting), s:module) . '.'
  endif
  " It ended by itself: let its last stderr lines in, then say why.
  call jobwait([job], 200)
  let a:inst.log = st.log
  let a:inst.status = st.status
  call s:throw_exited(a:inst, st.status)
endfunction

function! s:probe_on_stdout(st, job, data, event) abort
  " a:data is split at NL as readfile() would, which msgpackparse() takes; a
  " chunk continues the last line of the previous one.
  if empty(a:st.data)
    let a:st.data = copy(a:data)
  else
    let a:st.data[-1] .= a:data[0]
    call extend(a:st.data, a:data[1:])
  endif
endfunction

function! s:probe_on_stderr(st, job, data, event) abort
  call extend(a:st.log, filter(copy(a:data), 'v:val !=# ""'))
endfunction

function! s:probe_on_exit(st, job, code, event) abort
  let a:st.status = a:code
endfunction

function! s:probe_ready(st) abort
  return a:st.status isnot v:null || a:st.data !=# [] && a:st.data !=# ['']
endfunction

" The answer to request 1 among what arrived, v:null while it is incomplete.
function! s:probe_answer(st) abort
  if a:st.data ==# [] || a:st.data ==# ['']
    return v:null
  endif
  try
    let msgs = msgpackparse(a:st.data)
  catch
    return v:null
  endtry
  for m in msgs
    if type(m) == v:t_list && len(m) == 4 && m[0] == 1 && m[1] == 1
      return m
    endif
  endfor
  return v:null
endfunction

" The binary ended during the handshake (a configuration error, a crash):
" what it wrote to stderr says why.
function! s:throw_exited(inst, status) abort
  let s:failed[a:inst.bin] = a:inst
  let lines = filter(copy(a:inst.log), 'v:val !~# "^goda: .* exited with "')
  throw 'goda: ' . a:inst.bin . ' exited during the handshake (status ' . a:status . ')'
        \ . (empty(lines) ? ', without a message' : ":\n  " . join(lines, "\n  "))
endfunction

" Blocking call of a method of one binary, by its full name ('plugin.method').
" Request NAME of the binary of INST. With WAIT, no g:goda#request_timeout:
" as long as it takes.
function! s:rpc(inst, name, args, wait = 0) abort
  if has('nvim')
    if !s:nvim_timeout() || a:wait
      return call('rpcrequest', [a:inst.chan, a:name] + a:args)
    endif
    let timeout = get(g:, 'goda#request_timeout', 10000)
    " Lua would make a whole float (1.0) an integer: goda.raw carries the
    " request and its result in msgpack bytes, when the binary serves it
    " (host/nvim/rpc.go).
    if get(a:inst, 'raw', v:false)
      let [ok, r] = v:lua.require'goda'.request(a:inst.chan, timeout,
            \ 'goda.raw', [msgpackdump([[a:name, a:args]], 'B')])
      if ok
        " Lua gives the bytes as a Blob when they have a NUL, else as a
        " String: then msgpackparse() takes its lines.
        let r = msgpackparse(type(r) == v:t_blob ? r : split(r, "\n", 1))[0]
        " The items of a dict of msgpackparse() may be read-only (E46): it
        " leaves their flags unset. Those of a copy are not. (No deepcopy():
        " it takes as long as msgpackparse(), and breaks the special dicts,
        " whose _TYPE is compared with "is".)
        return type(r) == v:t_dict ? copy(r) : r
      endif
    else
      let [ok, r] = v:lua.require'goda'.request(a:inst.chan, timeout, a:name, a:args)
      if ok
        return r
      endif
    endif
    if r =~# '^Request timed out'
      throw 'goda: no answer to ' . a:name . ' within ' . timeout
            \ . ' ms (g:goda#request_timeout)'
    endif
    throw s:error(a:name, r)
  endif
  " (Vim has no timeout that means "no limit": about 24 days.)
  let r = a:wait
        \ ? ch_evalexpr(job_getchannel(a:inst.job), [a:name] + a:args, #{timeout: 0x7fffffff})
        \ : ch_evalexpr(job_getchannel(a:inst.job), [a:name] + a:args)
  if type(r) != v:t_dict
    throw 'goda: no answer to ' . a:name . ' (timed out, or the plugin exited)'
  endif
  if has_key(r, 'error')
    throw s:error(a:name, r.error)
  endif
  return get(r, 'result', v:null)
endfunction

" The error MSG of the method NAME ('plugin.method') as it is thrown, with
" the method: the message of a handler (of sdk.DecodeArgs(), say) tells
" which argument is wrong, not of which method.  Not twice: "unknown
" method" names it already.
function! s:error(name, msg) abort
  return 'goda: ' . (stridx(a:msg, a:name) < 0 ? a:name . ': ' : '') . a:msg
endfunction

function! s:route(plugin) abort
  if a:plugin ==# 'goda'
    throw 'goda: the plugin name "goda" is reserved (use goda#plugins())'
  endif
  let inst = get(s:routes, a:plugin, v:null)
  if (inst is v:null || !s:alive(inst)) && has_key(s:starters, a:plugin)
        \ && !has_key(s:starting, a:plugin) && !s:stopping
    call s:autostart(a:plugin)
    let inst = get(s:routes, a:plugin, v:null)
  endif
  if inst is v:null
    throw 'goda: unknown plugin "' . a:plugin . '" (is its binary started? see'
          \ . ' goda#plugins(); goda#register() starts it on a request)'
  endif
  if !s:alive(inst)
    throw 'goda: ' . inst.bin . ' (plugin "' . a:plugin . '") is not running; see goda#log("' . a:plugin . '")'
  endif
  return inst
endfunction

" Start the plugin as goda#register() said. A start that failed is not tried
" again (every request would wait for it and fail the same way): its error is
" given until goda#register() or goda#start() is called again.
function! s:autostart(plugin) abort
  if has_key(s:start_failed, a:plugin)
    throw 'goda: plugin "' . a:plugin . '" could not be started; call goda#register() or goda#start()'
          \ . ' again to try again. It failed with: ' . s:start_failed[a:plugin]
  endif
  let Starter = s:starters[a:plugin]
  let build = get(g:, 'goda#auto_build', 1) ? get(s:builds, a:plugin, {}) : {}
  let s:starting[a:plugin] = 1
  try
    " The binary is built first when there is none, and again (once) when
    " goda#start() refused it for the versions of its Vim script or of the
    " protocol (built before an update).
    if !empty(build) && !executable(build.bin)
      call s:auto_build(a:plugin, build, 'there is no binary')
    elseif !empty(build) && s:stale(build.bin)
      call s:auto_build_stale(a:plugin, build)
    endif
    let s:mismatched = ''
    try
      call s:start_with(Starter)
    catch
      if empty(build) || s:mismatched ==# ''
        throw v:exception
      endif
      call s:auto_build(a:plugin, build, 'the binary is of another version')
      call s:start_with(Starter)
    endtry
    if !goda#is_running(a:plugin)
      throw 'goda: starting plugin "' . a:plugin . '" did not start it ('
            \ . (type(Starter) == v:t_func ? string(Starter) : Starter) . ' does not serve it)'
    endif
  catch
    " (An error of Vim cannot be thrown again as it is.)
    let msg = v:exception =~# '^Vim' ? 'goda: starting plugin "' . a:plugin . '" failed: ' . v:exception : v:exception
    let s:start_failed[a:plugin] = msg
    throw msg
  finally
    call remove(s:starting, a:plugin)
  endtry
endfunction

function! s:start_with(Starter) abort
  if type(a:Starter) == v:t_func
    call a:Starter()
  else
    call goda#start(a:Starter)
  endif
endfunction

" Build the binary of PLUGIN (goda#register()'s "build"), as REASON says:
" a failure is that of its start.
function! s:auto_build(plugin, build, reason) abort
  echomsg 'goda: building the binary of "' . a:plugin . '" (' . a:reason . ')'
  call a:build.build()
endfunction

" Build the binary of PLUGIN again, its sources being newer: when that
" fails, the old binary is started all the same (with a warning), and not
" built again until the sources change once more.
function! s:auto_build_stale(plugin, build) abort
  let failed = a:build.bin . '.failed'
  try
    call s:auto_build(a:plugin, a:build, 'its sources are newer')
    call delete(failed)
  catch
    call writefile([], failed)
    echohl WarningMsg
    echomsg 'goda: building the binary of "' . a:plugin . '" failed; the old one is used: '
          \ . v:exception
    echohl None
  endtry
endfunction

" Are the sources of BIN newer than it, or than its last failed build
" (s:auto_build_stale())?
function! s:stale(bin) abort
  let failed = getftime(a:bin . '.failed')
  " After a failed build, only sources changed since: the workspace (and
  " an older stamp) were tried with it.
  return s:newer(a:bin, max([getftime(a:bin), failed]), failed <= getftime(a:bin))
endfunction

" ---------------------------------------------------------------------------
" Public API

" How to start PLUGIN when it is asked for and not running: STARTER is the
" binary (for goda#start()), or a Funcref that starts it. A plugin calls it at
" the top of its autoload script, and its requests start the binary when they
" need it.
function! goda#register(plugin, starter, opts = {}) abort
  if a:plugin ==# 'goda'
    throw 'goda: the plugin name "goda" is reserved'
  endif
  if type(a:starter) != v:t_string && type(a:starter) != v:t_func
    throw 'goda: goda#register(): the starter is a binary path or a Funcref'
  endif
  if type(a:opts) != v:t_dict
    throw 'goda: goda#register(): the options are a Dictionary'
  endif
  let s:starters[a:plugin] = a:starter
  " How to build its binary, when it is not there or of another version.
  if has_key(a:opts, 'build')
    if type(a:opts.build) != v:t_func || type(get(a:opts, 'bin', 0)) != v:t_string
      throw 'goda: goda#register(): "build" is a Funcref, with "bin" the binary it builds'
    endif
    let s:builds[a:plugin] = #{build: a:opts.build, bin: fnamemodify(expand(a:opts.bin, 1), ':p')}
  elseif has_key(s:builds, a:plugin)
    call remove(s:builds, a:plugin)
  endif
  " How goda#rebuild() builds it, instead of "build".
  if has_key(a:opts, 'rebuild')
    if type(a:opts.rebuild) != v:t_func
      throw 'goda: goda#register(): "rebuild" is a Funcref'
    endif
    let s:rebuilds[a:plugin] = a:opts.rebuild
  elseif has_key(s:rebuilds, a:plugin)
    call remove(s:rebuilds, a:plugin)
  endif
  " The options of goda#build() its build calls it with: what
  " goda#rebuild_async() builds in the background.
  if has_key(a:opts, 'prebuild')
    if type(a:opts.prebuild) != v:t_func
      throw 'goda: goda#register(): "prebuild" is a Funcref'
    endif
    let s:prebuilds[a:plugin] = a:opts.prebuild
  elseif has_key(s:prebuilds, a:plugin)
    call remove(s:prebuilds, a:plugin)
  endif
  " The version of the Vim script of the plugin (sdk.ScriptVersioner): a
  " binary of another is refused by goda#start().
  if has_key(a:opts, 'version')
    let s:script_versions[a:plugin] = #{version: a:opts.version,
          \ module: get(a:opts, 'module', '')}
  elseif has_key(s:script_versions, a:plugin)
    call remove(s:script_versions, a:plugin)
  endif
  if has_key(s:start_failed, a:plugin)
    call remove(s:start_failed, a:plugin)
  endif
endfunction

" Build the binary of PLUGIN again, as goda#register() said ("rebuild", or
" else "build"), or of every plugin registered so without PLUGIN (a binary
" once: the plugins it serves share it). A start that failed is tried again
" with the next request. Throws when the build fails (after the others, for
" every plugin), or when PLUGIN has no build.
function! goda#rebuild(...) abort
  if a:0
    if !s:can_rebuild(a:1)
      throw 'goda: goda#rebuild(): plugin "' . a:1 . '" has no build (it is not'
            \ . ' registered with "build" or "rebuild" of goda#register(): build its binary yourself)'
    endif
    call s:rebuild_one(a:1)
    return
  endif
  let errors = s:rebuild_all(s:rebuild_names())
  if !empty(errors)
    throw join(errors, "\n")
  endif
endfunction

" The plugins goda#rebuild() builds without a plugin: one of those a binary
" serves.
function! s:rebuild_names() abort
  let done = {}
  let names = []
  for name in sort(filter(keys(s:starters), 's:can_rebuild(v:val)'))
    let key = has_key(s:builds, name) ? s:builds[name].bin : string(s:rebuilds[name])
    if !has_key(done, key)
      let done[key] = 1
      call add(names, name)
    endif
  endfor
  return names
endfunction

" Build the plugins NAMES again: the errors of those that failed.
function! s:rebuild_all(names) abort
  let errors = []
  for name in a:names
    try
      call s:rebuild_one(name)
    catch
      call add(errors, v:exception)
    endtry
  endfor
  return errors
endfunction

" goda#rebuild() in the background: the go commands of the builds run as
" jobs, one after another (with "prebuild" of goda#register()), and then
" goda#rebuild() of the plugins (or of PLUGIN) takes the binaries built,
" unless their sources changed since. Does not wait, and does not throw for
" a build that fails: its error is shown (and in g:goda#build_log). Called
" again before it is done, it builds those plugins again after it.
function! goda#rebuild_async(...) abort
  if a:0 && !s:can_rebuild(a:1)
    throw 'goda: goda#rebuild_async(): plugin "' . a:1 . '" has no build (it is not'
          \ . ' registered with "build" or "rebuild" of goda#register(): build its binary yourself)'
  endif
  call s:rebuild_async(a:0 ? [a:1] : s:rebuild_names())
endfunction

" goda#rebuild_async() of the binaries that need it: those whose sources are
" newer (goda#outdated()), that are not there, or whose sources are not known
" (no stamp). The others are left as they are, and keep running.
function! goda#rebuild_outdated() abort
  let names = filter(s:rebuild_names(), 's:needs_rebuild(v:val)')
  if !empty(names)
    call s:rebuild_async(names)
  endif
endfunction

" Does the binary of PLUGIN need goda#rebuild_outdated()?
function! s:needs_rebuild(plugin) abort
  if has_key(s:builds, a:plugin)
    let bin = s:builds[a:plugin].bin
  elseif has_key(s:prebuilds, a:plugin)
    try
      let bin = fnamemodify(expand(s:prebuilds[a:plugin]().bin, 1), ':p')
    catch
      " (Its rebuild says why.)
      return 1
    endtry
  else
    return 1
  endif
  return !filereadable(bin) || !filereadable(bin . '.stamp') || goda#outdated(bin)
endfunction

" Is goda#rebuild_async() (or goda#rebuild_outdated()) building?
function! goda#rebuilding() abort
  return !empty(s:background)
endfunction

function! s:rebuild_async(names) abort
  if !empty(s:background)
    let s:background.again = uniq(sort(s:background.again + a:names))
    return
  endif
  let s:background = #{names: a:names, queue: [], total: 0, again: []}
  let bins = {}
  for name in a:names
    if !has_key(s:prebuilds, name)
      continue
    endif
    try
      let opts = s:prebuilds[name]()
      let bin = fnamemodify(expand(opts.bin, 1), ':p')
    catch
      " (goda#rebuild() of it says why. Thrown here, the run would never end.)
      continue
    endtry
    if !has_key(bins, bin)
      let bins[bin] = 1
      call add(s:background.queue, extend(copy(opts), #{bin: bin}))
    endif
  endfor
  let s:background.total = len(s:background.queue)
  call s:background_next()
endfunction

function! s:background_next() abort
  let run = s:background
  if empty(run.queue)
    " Not in the callback of a job: the plugins stop their binaries.
    call timer_start(0, function('s:background_done'))
    return
  endif
  let opts = remove(run.queue, 0)
  let label = get(opts, 'label', 'goda-' . opts.name)
  call s:progress(printf('goda: building %s in the background (%d/%d)',
        \ label, run.total - len(run.queue), run.total))
  call s:prebuild(opts, label, function('s:background_next'))
endfunction

function! s:background_done(...) abort
  let run = s:background
  let s:background = {}
  let errors = s:rebuild_all(run.names)
  if !empty(errors)
    echohl ErrorMsg
    for line in split(join(errors, "\n"), "\n")
      echomsg line
    endfor
    echohl None
  endif
  " (Those no longer registered are left out.)
  let again = filter(run.again, 's:can_rebuild(v:val)')
  if !empty(again)
    call s:rebuild_async(again)
  endif
endfunction

" Show MSG, but not over the command line being typed.
function! s:progress(msg) abort
  if mode() !~# '^[cr]'
    echo a:msg
  endif
endfunction

function! s:can_rebuild(plugin) abort
  return has_key(s:rebuilds, a:plugin) || has_key(s:builds, a:plugin)
endfunction

function! s:rebuild_one(plugin) abort
  if has_key(s:rebuilds, a:plugin)
    call s:rebuilds[a:plugin]()
  else
    call s:builds[a:plugin].build()
  endif
  if has_key(s:builds, a:plugin)
    " (A failed build of newer sources is forgotten: s:auto_build_stale().)
    call delete(s:builds[a:plugin].bin . '.failed')
  endif
  if has_key(s:start_failed, a:plugin)
    call remove(s:start_failed, a:plugin)
  endif
endfunction

" Start a plugin binary and return the names of the plugins it contains. Safe
" to call again for a binary that is already running. Throws if the binary
" cannot be started, speaks another protocol version (update and rebuild it), or contains
" a plugin whose name another running binary already serves.
function! goda#start(bin) abort
  " (expand() without 'wildignore': '*.exe' in it on Windows made it "".)
  let bin = fnamemodify(expand(a:bin, 1), ':p')
  if !executable(bin)
    throw 'goda: not executable: ' . bin
  endif
  let old = get(s:instances, bin, v:null)
  if old isnot v:null && s:alive(old)
    return copy(old.plugins)
  endif

  let inst = {'bin': bin, 'job': v:null, 'chan': 0, 'job_id': 0, 'log': [], 'plugins': [], 'status': v:null}
  if has('nvim')
    if !s:nvim_timeout()
      call s:nvim_probe(inst)
    endif
    let chan = jobstart([bin, '--transport=nvim'], {
          \ 'rpc': v:true,
          \ 'on_stderr': function('s:nvim_on_stderr', [inst]),
          \ 'on_exit': function('s:nvim_on_exit', [inst]),
          \ })
    if chan <= 0
      throw 'goda: failed to start ' . bin
    endif
    let inst.chan = chan
    let inst.job_id = chan
  else
    if !has('job') || !has('channel')
      throw 'goda: this Vim was built without +job/+channel'
    endif
    let inst.job = job_start([bin, '--transport=vim'], {
          \ 'mode': 'json',
          \ 'err_mode': 'nl',
          \ 'err_cb': function('s:vim_on_stderr', [inst]),
          \ 'exit_cb': function('s:vim_on_exit', [inst]),
          \ 'timeout': get(g:, 'goda#request_timeout', 10000),
          \ 'noblock': 1,
          \ })
    if job_status(inst.job) !=# 'run'
      throw 'goda: failed to start ' . bin
    endif
  endif

  " Handshake: protocol version and the plugins the binary contains.
  try
    let hello = s:rpc(inst, 'goda.hello', [])
  catch
    let msg = v:exception
    let status = s:wait_exit(inst, 1000)
    call s:kill(inst)
    let s:failed[bin] = inst
    if status isnot v:null
      call s:throw_exited(inst, status)
    endif
    throw 'goda: handshake with ' . bin . ' failed: ' . msg
          \ . "\n  The binary was probably built with an older goda.vim module: "
          \ . s:rebuild(keys(s:starting), s:module) . '.'
  endtry
  if has_key(s:failed, bin)
    call remove(s:failed, bin)
  endif
  let theirs = type(hello) == v:t_dict ? get(hello, 'protocol', 0) : 0
  if theirs != s:protocol
    call s:kill(inst)
    let s:mismatched = bin
    throw 'goda: ' . bin . ' speaks protocol ' . theirs . ', this goda.vim expects ' . s:protocol
          \ . '; ' . s:rebuild(keys(s:starting), s:module) . ', or update the goda.vim plugin'
  endif
  let plugins = sort(keys(hello.plugins))
  " Each plugin with the version of its Vim script: the binary is not of an
  " older or a newer plugin (built before it was updated, say).
  let versions = get(hello, 'scriptVersions', {})
  for name in plugins
    let want = get(s:script_versions, name, {})
    let got = type(versions) == v:t_dict ? get(versions, name, 0) : 0
    if !empty(want) && got != want.version
      call s:kill(inst)
      let s:failed[bin] = inst
      let s:mismatched = bin
      throw s:version_error(bin, name, got, want)
    endif
  endfor
  for name in plugins
    let other = get(s:routes, name, v:null)
    if other isnot v:null && other.bin !=# bin && s:alive(other)
      call s:kill(inst)
      throw 'goda: plugin "' . name . '" of ' . bin . ' is already served by ' . other.bin
    endif
  endfor

  let inst.plugins = plugins
  let inst.version = get(hello, 'version', '')
  " Neovim: the binary serves goda.raw (see s:rpc()).
  let inst.raw = get(hello, 'raw', v:false) is v:true
  let s:instances[bin] = inst
  for name in plugins
    let s:routes[name] = inst
    if has_key(s:start_failed, name)
      call remove(s:start_failed, name)
    endif
  endfor
  return copy(plugins)
endfunction

" What to do to build the binary of the plugins NAMES again, when it was
" built with an older MODULE (a Go module path, or ''): with
" g:goda#workspace, the build uses the plugins installed; otherwise MODULE
" has to be updated in the Go module that builds the binary.
function! s:rebuild(names, module) abort
  let builds = map(filter(copy(a:names), 's:can_rebuild(v:val)'),
        \ {_, name -> 'call goda#rebuild(' . string(name) . ')'})
  let how = 'build the binary again' . (empty(builds) ? '' : ' (' . join(builds, ', ') . ')')
  if a:module ==# '' || s:in_workspace(a:module)
    return how
  endif
  return 'update ' . a:module . ' in the Go module that builds the binary (go get -u '
        \ . a:module . ' && go mod tidy) and ' . how
endfunction

" Is the Go module MODULE one of the workspace (s:workspace())?
function! s:in_workspace(module) abort
  for dir in s:workspace()
    if s:go_mod(dir)[0] ==# a:module
      return 1
    endif
  endfor
  return 0
endfunction

" Why the binary bin of plugin name of the version got does not go with its
" Vim script (want: {version, module}), and what to do.
function! s:version_error(bin, name, got, want) abort
  let rebuild = s:rebuild([a:name], a:want.module)
  if a:got > a:want.version
    return 'goda: ' . a:bin . ' was built for a newer plugin "' . a:name . '" (version '
          \ . a:got . ') than its Vim script (version ' . a:want.version . '):'
          \ . ' update the plugin, or ' . rebuild
  endif
  return 'goda: ' . a:bin . ' was built for an older plugin "' . a:name . '"'
        \ . (a:got > 0 ? ' (version ' . a:got . ')' : '')
        \ . ' than its Vim script (version ' . a:want.version . '): ' . rebuild
endfunction

" Stop the binary that serves PLUGIN, or all binaries without an argument.
function! goda#stop(...) abort
  " While it waits for a binary to exit, Vim runs timers and callbacks: a
  " request of theirs does not start a registered plugin again meanwhile.
  let s:stopping += 1
  try
    call call('s:stop', a:000)
  finally
    let s:stopping -= 1
  endtry
endfunction

function! s:stop(...) abort
  let timeout = get(g:, 'goda#stop_timeout', 3000)
  if a:0 == 0
    for inst in values(s:instances)
      call s:kill(inst, timeout)
    endfor
    let s:instances = {}
    let s:routes = {}
    return
  endif
  let inst = get(s:routes, a:1, v:null)
  if inst is v:null
    return
  endif
  call s:kill(inst, timeout)
  for name in inst.plugins
    if get(s:routes, name, v:null) is inst
      call remove(s:routes, name)
    endif
  endfor
  if get(s:instances, inst.bin, v:null) is inst
    call remove(s:instances, inst.bin)
  endif
endfunction

" Running plugins: {name: binary path}.
function! goda#plugins() abort
  let r = {}
  for [name, inst] in items(s:routes)
    if s:alive(inst)
      let r[name] = inst.bin
    endif
  endfor
  return r
endfunction

" Is the binary serving PLUGIN running? Without an argument: is any running?
function! goda#is_running(...) abort
  if a:0 == 0
    return !empty(goda#plugins())
  endif
  let inst = get(s:routes, a:1, v:null)
  return inst isnot v:null && s:alive(inst)
endfunction

" What the binary serving PLUGIN wrote to stderr (it is kept after the binary
" exited). Without an argument: every binary's lines, prefixed with its name.
function! goda#log(...) abort
  if a:0 > 0
    let inst = get(s:routes, a:1, v:null)
    return inst is v:null ? [] : copy(inst.log)
  endif
  let all = map(copy(s:notify_errors), '"[notify] " . v:val')
  " Binaries whose start failed come first: they are what to look at.
  for inst in values(s:failed) + values(s:instances)
    let tag = '[' . fnamemodify(inst.bin, ':t') . '] '
    call extend(all, map(copy(inst.log), 'tag . v:val'))
  endfor
  return all
endfunction

" Blocking request to a plugin's method. Throws on failure.
function! goda#request(plugin, method, ...) abort
  return s:rpc(s:route(a:plugin), a:plugin . '.' . a:method, a:000)
endfunction

" Blocking request without g:goda#request_timeout: for a call that waits for
" the user (an input() of the plugin, say). Throws on failure.
function! goda#request_wait(plugin, method, ...) abort
  return s:rpc(s:route(a:plugin), a:plugin . '.' . a:method, a:000, 1)
endfunction

" Fire-and-forget notification to a plugin's method.
function! goda#notify(plugin, method, ...) abort
  let inst = s:route(a:plugin)
  let name = a:plugin . '.' . a:method
  if has('nvim')
    return call('rpcnotify', [inst.chan, name] + a:000)
  endif
  " id 0 tells the plugin that nobody waits for an answer
  call ch_sendraw(job_getchannel(inst.job), json_encode([0, [name] + a:000]) . "\n")
endfunction

" ---------------------------------------------------------------------------
" Building a plugin binary

" Build the configuration module of a plugin into its binary: OPTS.name is
" the plugin, OPTS.dir the module, OPTS.bin the binary. "go mod tidy" runs
" first (its failure only matters when the build fails), the binary is built
" next to the old one, and replaces it: the running one is stopped first
" (it is started again by the next request, once goda#register() said how).
" When the build fails, the old binary keeps running.
"
" With g:goda#workspace (the plugins installed: goda-pm.vim sets it), the
" modules of the plugins the configuration requires come from there, not
" from the versions its go.mod says: the Go side is that of the Vim script
" installed.
function! goda#build(opts) abort
  try
    call s:build(a:opts)
  catch
    call s:build_log(v:exception)
    " A Vim error cannot be thrown again as it is.
    throw v:exception =~# '^Vim' ? 'goda: ' . v:exception : v:exception
  endtry
endfunction

" Append MSG to g:goda#build_log, with the time, when it is set.
function! s:build_log(msg) abort
  let file = get(g:, 'goda#build_log', '')
  if file ==# ''
    return
  endif
  let file = expand(file, 1)
  silent! call mkdir(fnamemodify(file, ':h'), 'p')
  let lines = split(a:msg, "\n", 1)
  let lines[0] = strftime('%Y-%m-%d %H:%M:%S') . ' ' . lines[0]
  silent! call writefile(lines, file, 'a')
endfunction

function! s:build(opts) abort
  let name = a:opts.name
  let label = get(a:opts, 'label', 'goda-' . name)
  let dir = a:opts.dir
  let bin = a:opts.bin
  if !isdirectory(dir)
    throw label . ': no config directory: ' . dir
  endif
  call mkdir(fnamemodify(bin, ':h'), 'p')
  if s:install_prebuilt(a:opts, label)
    return
  endif

  " The module itself: not of a go.work of the user ($GOWORK, or one
  " above it).
  let [tidy, tidy_failed] = s:go(dir, 'mod tidy', 'off')

  try
    let [work, uses] = s:write_go_work(dir, fnamemodify(bin, ':h') . '/go.work')
  catch
    throw label . ': ' . v:exception
  endtry
  call s:remove_aside(bin)
  let tmp = bin . '.new' . (has('win32') ? '.exe' : '')
  " Without the workspace, not of a go.work of the user either.
  let [out, failed] = s:go(dir, 'build -o ' . shellescape(tmp) . ' .', work ==# '' ? 'off' : work)
  if failed
    call delete(tmp)
    throw label . ': go build failed:' . "\n" . out
          \ . (tidy_failed ? "\n" . 'go mod tidy failed too:' . "\n" . tidy : '')
          \ . s:workspace_hint(out, uses)
  endif

  call s:install(name, label, tmp, bin)
  let [out, failed] = s:go(dir, s:list_args, work ==# '' ? 'off' : work)
  call s:write_stamp(bin, s:stamp(dir, out, failed, uses))
  call s:built(label, bin, uses)
endfunction

" Put TMP, built, in the place of BIN: the binary serving NAME is stopped
" first when it is BIN.
function! s:install(name, label, tmp, bin) abort
  if fnamemodify(get(goda#plugins(), a:name, ''), ':p') ==# fnamemodify(a:bin, ':p')
    call goda#stop(a:name)
  endif
  if rename(a:tmp, a:bin) != 0 && !s:replace_aside(a:tmp, a:bin)
    call delete(a:tmp)
    throw a:label . ': cannot replace ' . a:bin
  endif
endfunction

function! s:built(label, bin, uses) abort
  echomsg a:label . ': built ' . a:bin
  call s:build_log(a:label . ': built ' . a:bin
        \ . (empty(a:uses) ? '' : ' (with ' . join(map(copy(a:uses), 'v:val[1]'), ', ') . ')'))
endfunction

" Are the sources goda#build() built BIN from newer than it, or gone? 0
" when they are not, or when that is not known: BIN was not built by
" goda#build() (or by an older goda.vim).
function! goda#outdated(bin) abort
  let bin = fnamemodify(expand(a:bin, 1), ':p')
  return s:newer(bin, getftime(bin))
endfunction

" Write the stamp of BIN (s:stamp()): what goda#outdated() compares it
" with, as make does. Of a binary built from the module DIR with the modules
" USES of the workspace (s:work_uses()):
"   dir	DIR, and uses USES: the workspace counts too, and one found
"	only later (the plugins installed after a first build, on a new
"	machine) builds it again
"   git	the directories of the modules in a git repository: their
"	HEAD, its branch and the packed refs (a pull or a checkout
"	changes one)
"   files	the files of the other modules (that of DIR always: the
"	configuration, often in a repository that changes for other
"	reasons): the Go files and the files embedded of their packages,
"	the directories of these (a file added or removed), go.mod and
"	go.sum
" The modules of the module cache, of a version, do not change. Without
" the stamp (go list failed), BIN is never outdated.
function! s:write_stamp(bin, stamp) abort
  let file = a:bin . '.stamp'
  call delete(file)
  if !empty(a:stamp)
    call writefile([json_encode(a:stamp)], file)
  endif
endfunction

" The arguments of go list for the stamp.
let s:list_args = 'list -deps -json=Dir,Standard,Module,GoFiles,CgoFiles,EmbedFiles .'

" The stamp of a binary built from the module DIR with the modules USES of
" the workspace (s:write_stamp()), from the output OUT of go list
" (s:list_args, with the go.work of the build), FAILED or not: {} when it
" is not known.
function! s:stamp(dir, out, failed, uses) abort
  if a:failed
    return {}
  endif
  " A stream of objects: one list.
  let json = matchstr(a:out, '\%(^\|\n\)\zs{\_.*\n}')->substitute('\n}\n{', '\n},\n{', 'g')
  try
    let packages = json_decode('[' . json . ']')
  catch
    return {}
  endtry
  let config = s:go_mod(a:dir)[0]
  let git = []
  let files = []
  let modules = {}
  for p in packages
    let m = get(p, 'Module', {})
    if get(p, 'Standard', v:false) || empty(m) || get(m, 'Version', '') !=# ''
      continue
    endif
    if get(m, 'Path', '') !=# config && isdirectory(m.Dir . '/.git')
      if !has_key(modules, m.Dir)
        call add(git, m.Dir)
      endif
    else
      if !has_key(modules, m.Dir)
        let files += [m.Dir . '/go.mod', m.Dir . '/go.sum']
              \ ->filter({_, f -> filereadable(f)})
      endif
      call add(files, p.Dir)
      for f in get(p, 'GoFiles', []) + get(p, 'CgoFiles', []) + get(p, 'EmbedFiles', [])
        call add(files, p.Dir . '/' . f)
      endfor
    endif
    let modules[m.Dir] = 1
  endfor
  return #{dir: s:full_dir(a:dir), uses: a:uses, git: git, files: files}
endfunction

" Is a source of BIN (its stamp) newer than the time SINCE, or gone? Or,
" unless the optional argument is 0, is the workspace another one?
function! s:newer(bin, since, ...) abort
  let stamp = a:bin . '.stamp'
  if !filereadable(stamp)
    return 0
  endif
  try
    let deps = json_decode(join(readfile(stamp), ''))
  catch
    return 0
  endtry
  return s:deps_newer(deps, a:since, get(a:, 1, 1))
endfunction

" Is a source of the stamp DEPS newer than the time SINCE, or gone? Or,
" with WORKSPACE, is the workspace another one?
function! s:deps_newer(deps, since, workspace) abort
  let deps = a:deps
  " The workspace another one, or not known (a stamp of an older goda.vim).
  if a:workspace && (!has_key(deps, 'dir')
        \ || s:work_uses(deps.dir)[0] !=# get(deps, 'uses', []))
    return 1
  endif
  for dir in get(deps, 'git', [])
    let head = dir . '/.git/HEAD'
    if !filereadable(head)
      return 1
    endif
    let ref = matchstr(get(readfile(head, '', 1), 0, ''), '^ref:\s*\zs\S\+')
    for f in [head, dir . '/.git/packed-refs'] + (ref ==# '' ? [] : [dir . '/.git/' . ref])
      if getftime(f) > a:since
        return 1
      endif
    endfor
  endfor
  for f in get(deps, 'files', [])
    let t = getftime(f)
    if t < 0 || t > a:since
      return 1
    endif
  endfor
  return 0
endfunction

" On MS-Windows a binary that runs (in another Vim, or one still exiting)
" can be neither removed nor replaced, but it can be renamed: BIN is moved
" aside ({bin}.old{n}), and TMP takes its place. The binaries moved aside
" are removed by a later build, once they no longer run.
function! s:replace_aside(tmp, bin) abort
  call s:remove_aside(a:bin)
  let n = 1
  while getftype(a:bin . '.old' . n) !=# ''
    let n += 1
  endwhile
  let old = a:bin . '.old' . n
  if rename(a:bin, old) != 0
    return 0
  endif
  if rename(a:tmp, a:bin) != 0
    call rename(old, a:bin)
    return 0
  endif
  return 1
endfunction

" Remove the binaries moved aside from BIN: those that still run stay.
function! s:remove_aside(bin) abort
  let dir = fnamemodify(a:bin, ':h')
  if !isdirectory(dir)
    return
  endif
  let pattern = '^\V' . escape(fnamemodify(a:bin, ':t'), '\') . '.old\d\+\$'
  for f in readdir(dir, {n -> n =~? pattern})
    call delete(dir . '/' . f)
  endfor
endfunction

" Run go ARGS in DIR, with $GOWORK set to GOWORK (unless it is v:null):
" [its output, whether it failed]. One command, no cd and no &&: those
" differ between shells (cmd.exe, PowerShell, sh); "go -C" runs go in DIR.
function! s:go(dir, args, gowork) abort
  let saved = exists('$GOWORK') ? $GOWORK : v:null
  try
    if a:gowork isnot v:null
      let $GOWORK = a:gowork
    endif
    let out = system('go -C ' . shellescape(a:dir) . ' ' . a:args)
    return [out, v:shell_error]
  finally
    if saved is v:null
      unlet! $GOWORK
    else
      let $GOWORK = saved
    endif
  endtry
endfunction

" ---------------------------------------------------------------------------
" Building in the background (goda#rebuild_async())

" Run go ARGS (a List) in DIR as a job, with $GOWORK set to GOWORK (unless it
" is v:null), and call DONE with its output and whether it failed, as
" s:go() gives them.
function! s:go_job(dir, args, gowork, Done) abort
  let st = #{out: [], err: [], ended: 0, failed: 0, Done: a:Done}
  let cmd = ['go', '-C', a:dir] + a:args
  let env = a:gowork is v:null ? {} : #{GOWORK: a:gowork}
  if has('nvim')
    let opts = #{stdin: 'null', stdout_buffered: v:true, stderr_buffered: v:true,
          \ on_stdout: function('s:go_job_nvim_out', [st.out]),
          \ on_stderr: function('s:go_job_nvim_out', [st.err]),
          \ on_exit: function('s:go_job_nvim_exit', [st])}
    if !empty(env)
      let opts.env = env
    endif
    try
      let job = jobstart(cmd, opts)
    catch
      let job = -1
    endtry
    if job <= 0
      call timer_start(0, {-> a:Done('cannot run go', 1)})
    endif
    return
  endif
  let opts = #{in_io: 'null', out_mode: 'raw', err_mode: 'raw',
        \ out_cb: {_, msg -> add(st.out, msg)},
        \ err_cb: {_, msg -> add(st.err, msg)},
        \ close_cb: {_ -> s:go_job_ended(st)},
        \ exit_cb: {_, status -> s:go_job_ended(st, status)}}
  if !empty(env)
    let opts.env = env
  endif
  let job = job_start(cmd, opts)
  if job_status(job) ==# 'fail'
    call timer_start(0, {-> a:Done('cannot run go', 1)})
  endif
endfunction

function! s:go_job_nvim_out(out, job, data, event) abort
  call add(a:out, join(a:data, "\n"))
endfunction

function! s:go_job_nvim_exit(st, job, code, event) abort
  call a:st.Done(join(a:st.out + a:st.err, ''), a:code != 0)
endfunction

" (Vim: the channel closed, and the job exited with STATUS: in any order.)
function! s:go_job_ended(st, ...) abort
  if a:0
    let a:st.failed = a:1 != 0
  endif
  let a:st.ended += 1
  if a:st.ended == 2
    call a:st.Done(join(a:st.out, '') . join(a:st.err, ''), a:st.failed)
  endif
endfunction

" Build as s:build() does with OPTS, into {bin}.next, with jobs: what
" s:install_prebuilt() takes. DONE is called once it is done.
function! s:prebuild(opts, label, Done) abort
  let bin = a:opts.bin
  let st = #{opts: a:opts, label: a:label, Done: a:Done, dir: a:opts.dir,
        \ next: bin . '.next' . (has('win32') ? '.exe' : ''),
        \ work: bin . '.next.work', uses: [], tidy: ''}
  if has_key(s:prebuilt, bin)
    call s:forget_prebuilt(remove(s:prebuilt, bin))
  endif
  if !isdirectory(st.dir)
    call s:prebuilt_failed(st, a:label . ': no config directory: ' . st.dir)
    return
  endif
  try
    call mkdir(fnamemodify(bin, ':h'), 'p')
  catch
    call s:prebuilt_failed(st, a:label . ': ' . v:exception)
    return
  endtry
  call s:go_job(st.dir, ['mod', 'tidy'], 'off', function('s:prebuild_tidied', [st]))
endfunction

function! s:prebuild_tidied(st, out, failed) abort
  let a:st.tidy = a:failed ? a:out : ''
  try
    let a:st.uses = s:write_go_work_lines(a:st.dir, a:st.work)
  catch
    call s:prebuilt_failed(a:st, a:st.label . ': ' . v:exception)
    return
  endtry
  if empty(a:st.uses)
    let a:st.work = ''
    call s:prebuild_go_build(a:st)
    return
  endif
  call s:go_job(a:st.dir, ['work', 'use', '.'], a:st.work,
        \ function('s:prebuild_work_used', [a:st]))
endfunction

function! s:prebuild_work_used(st, out, failed) abort
  if a:failed
    call s:prebuilt_failed(a:st, a:st.label . ': go work use failed:' . "\n" . a:out)
    return
  endif
  call s:prebuild_go_build(a:st)
endfunction

function! s:prebuild_go_build(st) abort
  call delete(a:st.next)
  call s:go_job(a:st.dir, ['build', '-o', a:st.next, '.'],
        \ a:st.work ==# '' ? 'off' : a:st.work, function('s:prebuild_go_built', [a:st]))
endfunction

function! s:prebuild_go_built(st, out, failed) abort
  if a:failed
    call delete(a:st.next)
    call s:prebuilt_failed(a:st, a:st.label . ': go build failed:' . "\n" . a:out
          \ . (a:st.tidy !=# '' ? "\n" . 'go mod tidy failed too:' . "\n" . a:st.tidy : '')
          \ . s:workspace_hint(a:out, a:st.uses))
    return
  endif
  call s:go_job(a:st.dir, split(s:list_args), a:st.work ==# '' ? 'off' : a:st.work,
        \ function('s:prebuild_listed', [a:st]))
endfunction

function! s:prebuild_listed(st, out, failed) abort
  let s:prebuilt[a:st.opts.bin] = #{dir: s:full_dir(a:st.dir), uses: a:st.uses,
        \ next: a:st.next, work: a:st.work, error: '',
        \ stamp: s:stamp(a:st.dir, a:out, a:failed, a:st.uses)}
  call a:st.Done()
endfunction

" (goda#build() throws it, and logs it then.)
function! s:prebuilt_failed(st, error) abort
  let s:prebuilt[a:st.opts.bin] = #{dir: s:full_dir(a:st.dir), uses: a:st.uses,
        \ next: '', work: a:st.work, error: a:error, stamp: {}}
  call a:st.Done()
endfunction

" Remove the files of P, a build in the background not used.
function! s:forget_prebuilt(p) abort
  for f in [a:p.next, a:p.work, a:p.work . '.sum']
    if f !=# '' && f !=# '.sum'
      call delete(f)
    endif
  endfor
endfunction

" Install the binary built in the background for OPTS (s:prebuild()), if it
" was built from the same module, the same workspace and the same sources:
" 1 when it is installed. Throws the error of a build in the background that
" failed (the same build would fail again).
function! s:install_prebuilt(opts, label) abort
  let bin = fnamemodify(expand(a:opts.bin, 1), ':p')
  if !has_key(s:prebuilt, bin)
    return 0
  endif
  let p = remove(s:prebuilt, bin)
  if p.dir !=# s:full_dir(a:opts.dir) || s:work_uses(a:opts.dir)[0] !=# p.uses
    call s:forget_prebuilt(p)
    return 0
  endif
  if p.error !=# ''
    call s:forget_prebuilt(p)
    throw p.error
  endif
  if empty(p.stamp) || !filereadable(p.next) || s:deps_newer(p.stamp, getftime(p.next), 0)
    call s:forget_prebuilt(p)
    return 0
  endif
  " The go.work, as s:build() leaves it.
  let work = fnamemodify(bin, ':h') . '/go.work'
  call delete(work)
  call delete(work . '.sum')
  if p.work !=# ''
    call rename(p.work, work)
    if filereadable(p.work . '.sum')
      call rename(p.work . '.sum', work . '.sum')
    endif
  endif
  call s:remove_aside(bin)
  call s:install(a:opts.name, a:label, p.next, bin)
  call s:write_stamp(bin, p.stamp)
  call s:built(a:label, bin, p.uses)
  return 1
endfunction

" The module path and the go version of the module DIR: ['', ''] without
" its go.mod.
function! s:go_mod(dir) abort
  let file = a:dir . '/go.mod'
  if !filereadable(file)
    return ['', '']
  endif
  let lines = readfile(file)
  let module = matchstr(get(filter(copy(lines), 'v:val =~# "^module\\s"'), 0, ''),
        \ '^module\s\+"\?\zs[^" \t]\+')
  let go = matchstr(get(filter(copy(lines), 'v:val =~# "^go\\s"'), 0, ''),
        \ '^go\s\+\zs\S\+')
  return [module, go]
endfunction

" The modules the module DIR requires (its go.mod, tidied: all of them).
function! s:go_requires(dir) abort
  let requires = {}
  let file = a:dir . '/go.mod'
  if !filereadable(file)
    return requires
  endif
  let in_require = 0
  for line in readfile(file)
    let line = substitute(line, '//.*', '', '')
    if line =~# '^require\s*($'
      let in_require = 1
      continue
    elseif in_require && line =~# '^\s*)'
      let in_require = 0
      continue
    endif
    let m = matchlist(line, in_require
          \ ? '^\s*"\?\([^" \t]\+\)"\?\s\+v'
          \ : '^require\s\+"\?\([^" \t]\+\)"\?\s\+v')
    if !empty(m)
      let requires[m[1]] = 1
    endif
  endfor
  return requires
endfunction

" Is the go version A older than B?
function! s:go_older(a, b) abort
  let a = map(split(matchstr(a:a, '^[0-9.]\+'), '\.'), 'str2nr(v:val)')
  let b = map(split(matchstr(a:b, '^[0-9.]\+'), '\.'), 'str2nr(v:val)')
  for i in range(max([len(a), len(b)]))
    let x = get(a, i, 0)
    let y = get(b, i, 0)
    if x != y
      return x < y
    endif
  endfor
  return 0
endfunction

" The directories of the Go modules of the plugins installed: those of
" g:goda#workspace when it is set (goda-pm.vim sets it; [] for the versions
" of go.mod), else those found (s:find_workspace()).
function! s:workspace() abort
  return exists('g:goda#workspace') ? g:goda#workspace : s:find_workspace()
endfunction

" The directories with a go.mod, in this order: those of 'runtimepath', the
" packages of 'packpath' (start and opt), and the directories next to those
" of 'runtimepath' with a go.mod: a plugin manager keeps its plugins in one
" directory, those it has not loaded yet (lazy) too. The first directory of
" a module is used (s:write_go_work()), and only the modules the
" configuration requires.
function! s:find_workspace() abort
  let dirs = []
  let parents = []
  for dir in s:split_option(&runtimepath)
    let dir = s:full_dir(expand(dir, 1))
    if filereadable(dir . '/go.mod')
      call add(dirs, dir)
      call add(parents, fnamemodify(dir, ':h'))
    endif
  endfor
  let files = globpath(&packpath, 'pack/*/start/*/go.mod', 1, 1)
        \ + globpath(&packpath, 'pack/*/opt/*/go.mod', 1, 1)
  for parent in uniq(sort(parents))
    let files += globpath(escape(parent, ','), '*/go.mod', 1, 1)
  endfor
  let dirs += map(files, {_, f -> s:full_dir(fnamemodify(f, ':h'))})
  " (A directory found twice is there once.)
  let found = []
  for dir in dirs
    if index(found, dir) < 0
      call add(found, dir)
    endif
  endfor
  return found
endfunction

" DIR full, without a separator at the end.
function! s:full_dir(dir) abort
  return fnamemodify(a:dir, ':p')->substitute('.\zs[/\\]$', '', '')
endfunction

" The items of the option VALUE (a comma separated list, "\," a comma).
function! s:split_option(value) abort
  return split(a:value, '\\\@<!,')->map({_, v -> substitute(v, '\\,', ',', 'g')})
endfunction

" The modules of the workspace (s:workspace()) the module DIR requires,
" [module, directory] each, and the go version of a go.work of them: the
" newest of theirs and of DIR. The modules are sorted: they are compared with
" those of a build (s:deps_newer()), and the order of the workspace, which
" is not the same when it is found, does not change the binary.
function! s:work_uses(dir) abort
  let requires = s:go_requires(a:dir)
  let go = s:go_mod(a:dir)[1]
  let uses = []
  let seen = {}
  for module_dir in s:workspace()
    let [module, module_go] = s:go_mod(module_dir)
    if module ==# '' || !has_key(requires, module) || has_key(seen, module)
      continue
    endif
    let seen[module] = 1
    call add(uses, [module, s:native_path(fnamemodify(module_dir, ':p')
          \ ->substitute('[/\\]$', '', ''))])
    if go ==# '' || s:go_older(go, module_go)
      let go = module_go
    endif
  endfor
  return [sort(uses), go]
endfunction

" Write the go.work FILE of the module DIR and the modules of the
" workspace it requires (s:work_uses()), and give its path ('' when it
" requires none) and the modules used, [module, directory] each.
function! s:write_go_work(dir, file) abort
  let uses = s:write_go_work_lines(a:dir, a:file)
  if empty(uses)
    return ['', []]
  endif
  " The module itself is added by go: the directory as go sees it, which
  " the build compares with the current directory (go resolves the symbolic
  " links, /var is /private/var on macOS, and the short names of
  " MS-Windows).
  let [out, failed] = s:go(a:dir, 'work use .', a:file)
  if failed
    throw 'go work use failed:' . "\n" . out
  endif
  return [a:file, uses]
endfunction

" Write the go.work FILE of the modules of the workspace the module DIR
" requires, without DIR ("go work use ." adds it), and give those modules
" ([] and no FILE when it requires none).
function! s:write_go_work_lines(dir, file) abort
  call delete(a:file)
  call delete(a:file . '.sum')
  let [uses, go] = s:work_uses(a:dir)
  if empty(uses)
    return []
  endif
  let lines = ['// Written by goda#build(): the plugins installed (g:goda#workspace).']
  if go !=# ''
    call add(lines, 'go ' . go)
  endif
  call add(lines, 'use (')
  for use in uses
    call add(lines, "\t" . json_encode(substitute(use[1], '\\', '/', 'g')))
  endfor
  call add(lines, ')')
  call writefile(lines, a:file)
  return uses
endfunction

" PATH with the separators of the system: "\" on MS-Windows (unless
" 'shellslash'), which a path of g:goda#workspace may mix with "/".
function! s:native_path(path) abort
  if !has('win32')
    return a:path
  endif
  return &shellslash ? tr(a:path, '\', '/') : tr(a:path, '/', '\')
endfunction

" The hint of a build with the modules USES of g:goda#workspace that failed
" with OUT: they are not the versions of go.mod, and a plugin installed older
" than the configuration is a usual cause ("go get" changes nothing).  A
" package go found in none of them is said with its module.
function! s:workspace_hint(out, uses) abort
  if empty(a:uses)
    return ''
  endif
  let missing = []
  let start = 0
  while 1
    let [pkg, from, start] = matchstrpos(a:out,
          \ 'no required module provides package \zs[^ ;]\+', start)
    if from < 0
      break
    endif
    call add(missing, pkg)
  endwhile
  let lines = ['', 'The modules of the plugins installed are used, '
        \ . 'not the versions of go.mod (g:goda#workspace):']
  for [module, dir] in a:uses
    let line = "\t" . module . ': ' . dir
    let pkgs = filter(copy(missing), {_, p -> p ==# module || stridx(p, module . '/') == 0})
    if !empty(pkgs)
      let line .= ' (without ' . join(pkgs, ', ') . ')'
    endif
    call add(lines, line)
  endfor
  call add(lines, 'A plugin installed older than the configuration is a usual cause: '
        \ . 'update it, then build again ("go get" in the configuration changes nothing).')
  return join(lines, "\n")
endfunction

" ---------------------------------------------------------------------------
" Helpers called BY the plugin binary on the Vim transport (host/vim). Vim
" reports a failed call as the bare string "ERROR", which cannot be told apart
" from a function returning "ERROR", so errors are caught here and answered as
" [0, result] or [1, message]. Not part of the public API.

function! goda#_call(fn, args) abort
  try
    return [0, call(a:fn, a:args)]
  catch
    return [1, v:exception]
  finally
    call s:show_cursor()
  endtry
endfunction

" Vim does not redraw after it ran what a channel sent, as it does after a
" callback or a timer. Redrawing the command line (:redraw in a function,
" as pum.vim opening its popup there) hides the cursor, and the cursor stays
" hidden until the next key when Vim was waiting for one. A timer that
" fires redraws the command line and shows the cursor again, so one that
" does nothing is started.
let s:cursor_timer = get(s:, 'cursor_timer', -1)

function! s:show_cursor() abort
  if s:cursor_timer < 0 && mode() ==# 'c'
    let s:cursor_timer = timer_start(0, {-> s:cursor_timer_fired()})
  endif
endfunction

function! s:cursor_timer_fired() abort
  let s:cursor_timer = -1
endfunction

" sdk.Host.Notify: nobody waits for the result, so an error is kept for
" goda#log() instead of being answered.
"
" Neovim runs the notifications of a channel while it waits in rpcrequest()
" on it, and wants the answers of the requests it makes meanwhile before
" that of the one it waits for: a notification that makes a request (an
" autocommand of a window it opens) while the binary answers the request
" waited for fails ("unknown request id"). So on Neovim a notification is
" run once Neovim is back to its loop (a timer, which does not run in
" rpcrequest()), or before the next call of the binary (goda#_ncall() and
" the others), so that it still runs before what the binary sends after it.
let s:pending = get(s:, 'pending', [])
let s:flush_timer = get(s:, 'flush_timer', -1)

function! goda#_notify(fn, args) abort
  if has('nvim')
    call add(s:pending, [a:fn, a:args])
    if s:flush_timer < 0
      let s:flush_timer = timer_start(0, {-> s:flush_timer_fired()})
    endif
    return
  endif
  call s:run_notify(a:fn, a:args)
  call s:show_cursor()
endfunction

function! s:run_notify(fn, args) abort
  try
    call call(a:fn, a:args)
  catch
    call add(s:notify_errors, a:fn . ': ' . v:exception)
    if len(s:notify_errors) > 100
      call remove(s:notify_errors, 0)
    endif
  endtry
endfunction

function! s:flush_timer_fired() abort
  let s:flush_timer = -1
  call goda#_flush()
endfunction

" Run the notifications not run yet, in order.
function! goda#_flush() abort
  while !empty(s:pending)
    let [fn, args] = remove(s:pending, 0)
    call s:run_notify(fn, args)
  endwhile
endfunction

" Helpers called BY the plugin binary on the Neovim transport (host/nvim):
" the notifications sent before first. Errors are Neovim's own.
function! goda#_ncall(fn, args) abort
  call goda#_flush()
  return call(a:fn, a:args)
endfunction

function! goda#_neval(expr) abort
  call goda#_flush()
  return eval(a:expr)
endfunction

function! goda#_ncmd(cmd) abort
  call goda#_flush()
  execute a:cmd
endfunction

function! goda#_eval(expr) abort
  try
    return [0, eval(a:expr)]
  catch
    return [1, v:exception]
  finally
    call s:show_cursor()
  endtry
endfunction

function! goda#_cmd(cmd) abort
  try
    execute a:cmd
    return [0, v:null]
  catch
    return [1, v:exception]
  finally
    call s:show_cursor()
  endtry
endfunction
