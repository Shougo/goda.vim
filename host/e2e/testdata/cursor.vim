" Run by e2e.vim in a terminal of Vim: typing on the command line makes the
" plugin "test" redraw Vim ($GODA_CURSOR_BY: "call" or "notify").
set nocompatible
set runtimepath^=$GODA_RTP
call goda#start($GODA_BIN)
autocmd CmdlineChanged * call goda#notify('test', 'redraw', $GODA_CURSOR_BY)
" Called by the plugin: as pum.vim does (not through execute(), which keeps
" the command line as it is).
function! GodaTestRedraw() abort
  redraw
endfunction
