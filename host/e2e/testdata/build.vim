" goda#build() with g:goda#workspace, run by TestBuild: the results go to
" $GODA_OUT, one "name<Tab>value" a line.
set nocompatible
execute 'set runtimepath^=' . fnameescape($GODA_RTP)

let s:out = []
function! s:put(name, value) abort
  call add(s:out, a:name . "\t" . (type(a:value) == v:t_string ? a:value : string(a:value)))
endfunction

let s:bin = $GODA_BUILD_DIR . '/bin/cfg' . (has('win32') ? '.exe' : '')
let s:opts = #{name: 'cfg', dir: $GODA_BUILD_DIR . '/cfg', bin: s:bin}
let $GOWORK = 'kept'
let g:goda#build_log = $GODA_BUILD_DIR . '/log/build.log'

" Without the workspace ([]: the versions of go.mod): example.com/godalib
" cannot be downloaded.
let g:goda#workspace = []
try
  call goda#build(s:opts)
  call s:put('no_workspace', 'built')
catch
  call s:put('no_workspace', v:exception =~# 'goda-cfg: go build failed' ? 'failed' : v:exception)
  " Without the workspace, no hint about it.
  call s:put('no_workspace_hint', v:exception =~# 'g:goda#workspace')
endtry
call s:put('no_workspace_bin', filereadable(s:bin))

" Without the workspace, a go.work of the user above the configuration is
" not used either: it would give example.com/godalib.
call writefile(['go 1.22.1', 'use (', "\t./cfg", "\t./lib", ')'], $GODA_BUILD_DIR . '/go.work')
unlet $GOWORK
try
  call goda#build(s:opts)
  call s:put('user_go_work', trim(system(shellescape(s:bin))))
catch
  call s:put('user_go_work', v:exception =~# 'goda-cfg: go build failed' ? 'failed' : v:exception)
endtry
call s:put('user_go_work_bin', filereadable(s:bin))
call delete($GODA_BUILD_DIR . '/go.work')
let $GOWORK = 'kept'

" Without g:goda#workspace, the modules are found: in 'runtimepath' first,
" then in the packages, then next to the plugins of 'runtimepath' (a plugin
" manager keeps those it has not loaded there too).
unlet g:goda#workspace
let s:rtp = &runtimepath
function! s:found(name) abort
  try
    call goda#build(s:opts)
    call s:put(a:name, trim(system(shellescape(s:bin))))
  catch
    call s:put(a:name, v:exception)
  endtry
endfunction
let &packpath = $GODA_BUILD_DIR
execute 'set runtimepath+=' . fnameescape($GODA_BUILD_DIR . '/rtp/godalib')
call s:found('found_rtp')
let &runtimepath = s:rtp
call s:found('found_pack')
let &packpath = $GODA_BUILD_DIR . '/none'
execute 'set runtimepath+=' . fnameescape($GODA_BUILD_DIR . '/plugged/plugin')
call s:found('found_lazy')
" A module in a git repository: its refs, not its files ('runtimepath' as
" it was built with: the workspace found counts too).
call s:put('stamp_git', len(json_decode(join(readfile(s:bin . '.stamp'), '')).git))
sleep 1100m
let s:lazy = $GODA_BUILD_DIR . '/plugged/godalib'
call writefile(readfile(s:lazy . '/lib.go'), s:lazy . '/lib.go')
call s:put('outdated_git_file', goda#outdated(s:bin))
call writefile(readfile(s:lazy . '/.git/refs/heads/main'), s:lazy . '/.git/refs/heads/main')
call s:put('outdated_git', goda#outdated(s:bin))
let &runtimepath = s:rtp

" The workspace: the module the configuration requires is used; the other
" one (whose go.mod cannot be resolved) is not.
let g:goda#workspace = [$GODA_BUILD_DIR . '/other', $GODA_BUILD_DIR . '/lib', $GODA_BUILD_DIR . '/lib2']
try
  call goda#build(s:opts)
  call s:put('workspace', trim(system(shellescape(s:bin))))
catch
  call s:put('workspace', v:exception)
endtry
call s:put('gowork_restored', $GOWORK)
let s:work = readfile($GODA_BUILD_DIR . '/bin/go.work')
call s:put('go_version', filter(copy(s:work), 'v:val =~# "^go "'))
call s:put('uses', len(filter(copy(s:work), 'v:val =~# "^\t"')))
call s:put('other_used', len(filter(copy(s:work), 'v:val =~# "other"')))

" Outdated as make says: a file of the sources (of the modules not in a git
" repository) newer than the binary, or a file added.
call s:put('outdated_built', goda#outdated(s:bin))
let s:stamp = json_decode(join(readfile(s:bin . '.stamp'), ''))
call s:put('stamp_files', [
      \ len(filter(copy(s:stamp.files), {_, f -> f =~# '[/\\]lib[/\\]lib\.go$'})),
      \ len(filter(copy(s:stamp.files), {_, f -> f =~# '[/\\]cfg[/\\]main\.go$'})),
      \ len(s:stamp.git)])
let s:lib = $GODA_BUILD_DIR . '/lib'
sleep 1100m
call writefile(readfile(s:lib . '/lib.go'), s:lib . '/lib.go')
call s:put('outdated_file', goda#outdated(s:bin))
call goda#build(s:opts)
call s:put('outdated_rebuilt', goda#outdated(s:bin))
sleep 1100m
call writefile(['package godalib'], s:lib . '/extra.go')
call s:put('outdated_dir', goda#outdated(s:bin))
call goda#build(s:opts)
" Not known: no stamp.
call s:put('outdated_none', goda#outdated($GODA_BUILD_DIR . '/none'))

" The workspace counts too: the modules of it the configuration requires.
let s:ws = g:goda#workspace
call s:put('outdated_same_workspace', goda#outdated(s:bin))
let g:goda#workspace = [$GODA_BUILD_DIR . '/lib']
call s:put('outdated_not_required', goda#outdated(s:bin))
let g:goda#workspace = [$GODA_BUILD_DIR . '/lib2', $GODA_BUILD_DIR . '/lib']
call s:put('outdated_other_dir', goda#outdated(s:bin))
let g:goda#workspace = []
call s:put('outdated_no_workspace', goda#outdated(s:bin))
let g:goda#workspace = s:ws
" Built without the workspace, which is found later (the plugins installed
" after a first build, on a new machine); or a stamp of an older goda.vim.
let s:stamp = json_decode(join(readfile(s:bin . '.stamp'), ''))
let s:stamp.uses = []
call writefile([json_encode(s:stamp)], s:bin . '.stamp')
call s:put('outdated_found_later', goda#outdated(s:bin))
call remove(s:stamp, 'dir')
call remove(s:stamp, 'uses')
call writefile([json_encode(s:stamp)], s:bin . '.stamp')
call s:put('outdated_old_stamp', goda#outdated(s:bin))
call goda#build(s:opts)
call s:put('outdated_rebuilt_workspace', goda#outdated(s:bin))

" The order of the workspace does not count (that of g:goda#workspace is not
" that of the modules found without it).
let s:two = #{name: 'two', dir: $GODA_BUILD_DIR . '/two', bin: s:bin . '-two'}
let g:goda#workspace = [$GODA_BUILD_DIR . '/lib', $GODA_BUILD_DIR . '/another']
try
  call goda#build(s:two)
  call reverse(g:goda#workspace)
  call s:put('outdated_order', [
        \ len(json_decode(join(readfile(s:two.bin . '.stamp'), '')).uses),
        \ goda#outdated(s:two.bin)])
catch
  call s:put('outdated_order', v:exception)
endtry
let g:goda#workspace = s:ws

" goda#rebuild_async(): the go commands run in the background, and the
" rebuild only installs the binary they built: here without go.
function! s:wait_rebuilt() abort
  for i in range(1200)
    if !goda#rebuilding()
      return 1
    endif
    sleep 50m
  endfor
  return 0
endfunction
let s:touch = ''
function! s:rebuild_without_go() abort
  if s:touch !=# ''
    " The sources changed after the build in the background.
    sleep 1100m
    call writefile(readfile(s:touch), s:touch)
  endif
  let path = $PATH
  let $PATH = $GODA_BUILD_DIR . '/none'
  try
    call goda#build(s:opts)
  finally
    let $PATH = path
  endtry
endfunction
call goda#register('cfg', s:bin, #{build: {-> goda#build(s:opts)}, bin: s:bin,
      \ rebuild: function('s:rebuild_without_go'), prebuild: {-> s:opts}})
function! s:built_count() abort
  return len(filter(readfile(g:goda#build_log), {_, l -> l =~# 'goda-cfg: built '}))
endfunction
function! s:next_files() abort
  return readdir($GODA_BUILD_DIR . '/bin', {n -> n =~# '\.next'})
endfunction
sleep 1100m
call writefile(readfile(s:lib . '/lib.go'), s:lib . '/lib.go')
let s:built = s:built_count()
call goda#rebuild_async()
call s:put('async_running', goda#rebuilding())
call s:put('async_done', s:wait_rebuilt())
call s:put('async_built', s:built_count() - s:built)
call s:put('async_outdated', goda#outdated(s:bin))
call s:put('async_bin', trim(system(shellescape(s:bin))))
call s:put('async_go_work', filereadable($GODA_BUILD_DIR . '/bin/go.work'))
call s:put('async_next', s:next_files())
" Called again before it is done: built again after it.
let s:built = s:built_count()
call goda#rebuild_async()
call goda#rebuild_async('cfg')
call s:wait_rebuilt()
call s:put('async_again', s:built_count() - s:built)
" The sources changed since: not installed, but built again (which fails
" without go).
let s:touch = s:lib . '/lib.go'
messages clear
call goda#rebuild_async()
call s:wait_rebuilt()
let s:touch = ''
call s:put('async_changed', goda#outdated(s:bin))
call s:put('async_changed_error', execute('messages') =~# 'goda-cfg: ')
call s:put('async_changed_next', s:next_files())
" A build that fails: its error, without building again.
let g:goda#workspace = []
messages clear
call goda#rebuild_async()
call s:wait_rebuilt()
call s:put('async_failed', execute('messages') =~# 'goda-cfg: go build failed:\_.*godalib')
call s:put('async_failed_bin', trim(system(shellescape(s:bin))))
let g:goda#workspace = s:ws
call goda#build(s:opts)
" goda#rebuild_outdated(): only what needs it.
function! s:count_outdated() abort
  let built = s:built_count()
  call goda#rebuild_outdated()
  call s:wait_rebuilt()
  return s:built_count() - built
endfunction
call s:put('rebuild_outdated_fresh', s:count_outdated())
sleep 1100m
call writefile(readfile(s:lib . '/lib.go'), s:lib . '/lib.go')
call s:put('rebuild_outdated_newer', s:count_outdated())
call s:put('rebuild_outdated_again', s:count_outdated())
call delete(s:bin . '.stamp')
call s:put('rebuild_outdated_unknown', s:count_outdated())
call delete(s:bin)
call s:put('rebuild_outdated_none', s:count_outdated())
" The options of a build that cannot be had, or its directory not made: the
" rebuild says why, and the next one runs.
function! s:bad_prebuild() abort
  throw 'no options'
endfunction
call writefile([], $GODA_BUILD_DIR . '/file')
for [s:name, s:prebuild] in [
      \ ['options', function('s:bad_prebuild')],
      \ ['mkdir', {-> extend(#{bin: $GODA_BUILD_DIR . '/file/bin/cfg'}, s:opts, 'keep')}]]
  call goda#register('bad', s:bin, #{rebuild: {-> goda#build(s:prebuild())}, prebuild: s:prebuild})
  messages clear
  try
    call goda#rebuild_async('bad')
  catch
    call s:put('async_bad_' . s:name . '_thrown', v:exception)
  endtry
  let s:i = 0
  while goda#rebuilding() && s:i < 100
    sleep 50m
    let s:i += 1
  endwhile
  call s:put('async_bad_' . s:name, [goda#rebuilding(),
        \ execute('messages') =~# (s:name ==# 'options' ? 'no options' : 'E739')])
endfor

" A configuration that needs a package the plugin installed does not have:
" the build failure says which module comes from where, and why.
try
  call goda#build(#{name: 'newer', dir: $GODA_BUILD_DIR . '/newer',
        \ bin: $GODA_BUILD_DIR . '/bin/newer' . (has('win32') ? '.exe' : '')})
  call s:put('older_plugin', 'built')
catch
  call s:put('older_plugin', matchstr(v:exception, '\n\t\zsexample\.com/godalib: [^\n]*'))
  call s:put('older_hint', v:exception =~# 'update it, then build again')
endtry

" A binary that runs (not stopped by goda#build()): it is replaced all the
" same (on MS-Windows, it is moved aside), and what was moved aside is
" removed by the next build, once it no longer runs.
if has('nvim')
  let s:job = jobstart([s:bin, 'wait'])
else
  let s:job = job_start([s:bin, 'wait'])
endif
sleep 500m
try
  call goda#build(s:opts)
  call s:put('running', trim(system(shellescape(s:bin))))
catch
  call s:put('running', v:exception)
endtry
call s:put('running_tmp', getftype(s:bin . '.new' . (has('win32') ? '.exe' : '')) !=# '')
if has('nvim')
  call jobstop(s:job)
  call jobwait([s:job], 5000)
else
  call job_stop(s:job, 'kill')
  for s:i in range(500)
    if job_status(s:job) !=# 'run'
      break
    endif
    sleep 10m
  endfor
endif
sleep 500m
try
  call goda#build(s:opts)
catch
  call s:put('rebuilt', v:exception)
endtry
call s:put('aside_removed', readdir($GODA_BUILD_DIR . '/bin', {n -> n =~# '\.old'}))

" The builds, in the log: the ones that failed and the ones built.
let s:log = readfile(g:goda#build_log)
call s:put('log_failed', len(filter(copy(s:log), {_, l -> l =~# '^\d\{4}-\d\d-\d\d \d\d:\d\d:\d\d goda-cfg: go build failed:'})) > 0)
call s:put('log_built', len(filter(copy(s:log), {_, l -> l =~# '^\d\{4}-\d\d-\d\d \d\d:\d\d:\d\d goda-cfg: built .* (with .*lib)$'})) > 0)
call writefile(s:out, $GODA_OUT)
qall!
