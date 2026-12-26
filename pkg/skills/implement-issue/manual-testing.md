# Manual verification recipes

Use these only when the repo doesn't document its own way to run and check the
app. Repo instructions always win. Each recipe ends with evidence you can quote:
captured output, an HTTP response or a screenshot.

Everything you start here runs under a time limit (see "Time limits on blocking
commands" in [SKILL.md](SKILL.md)): `timeout -k 10s <limit> <cmd>`, with the limit from
`brief.md` or a few minutes. For apps and servers the limit is only an upper
bound in case cleanup is missed; still stop them explicitly. Exit 124 or 137
means the command timed out: report it as a failure.

## Interactive programs (TUIs, editors, REPLs) with tmux

tmux lets you start an interactive program, type into it and read the screen,
without a real terminal.

```bash
tmux -L verify-<repo>-<issue> new-session -d -s app -x 200 -y 50      # detached, fixed size for stable output
tmux -L verify-<repo>-<issue> send-keys -t app 'timeout -k 10s 10m <command to start the app>; echo "app exit=$?"' Enter  # upper bound
sleep 1                                                        # give it time to draw; poll instead if slow
tmux -L verify-<repo>-<issue> capture-pane -t app -p                  # print the visible screen
tmux -L verify-<repo>-<issue> send-keys -t app 'some input' Enter     # type text
tmux -L verify-<repo>-<issue> send-keys -t app Escape                 # special keys: Escape, Enter, Tab, C-c, Up, Down...
tmux -L verify-<repo>-<issue> capture-pane -t app -p -S -200          # include 200 lines of scrollback
tmux -L verify-<repo>-<issue> kill-server                             # always clean up
```

`-L verify-<repo>-<issue>` is a tmux server of your own, apart from the user's sessions and those
of other workers. Write the repository's name and the issue number out in every command, and don't keep the name in a shell variable: it may
be empty in the next command, and tmux would then act on another session.

Tips:
- Poll for the expected text instead of long sleeps:
  `for i in $(seq 20); do tmux -L verify-<repo>-<issue> capture-pane -t app -p | grep -q 'READY' && break; sleep 0.5; done`.
- Use a throwaway config/home so the user's real setup doesn't skew the result or
  get changed. For Neovim, for example: `nvim --clean -u <minimal-init>`, or point
  `XDG_CONFIG_HOME`/`XDG_DATA_HOME`/`XDG_STATE_HOME` at a temp directory and load
  the plugin from the working tree.
- Many editors and REPLs can also run headless with commands and print results,
  e.g. `timeout -k 10s 1m nvim --headless -c '<cmd>' -c 'qa!'` (a headless editor
  that hits a prompt waits forever). That is easier to assert on; use tmux
  when you need to see what is drawn on screen or how it reacts to keys.
- Check error output as well as the happy path: messages, logs, `:messages` in Vim.
- Before sending input, check the app is still running:
  `tmux -L verify-<repo>-<issue> capture-pane -t app -p | grep -q 'app exit=[0-9]'` must find nothing (the
  echoed command line itself contains `app exit=`, so match the digit). Once the
  app exits or hits its limit, keys go to the shell instead. `app exit=124` (or
  137) means it timed out.
- Always `kill-server` with your `-L`, even when a step fails.

## Command-line tools

Build the binary from the working tree, then run the commands from the acceptance
criteria, each under a limit, e.g. `timeout -k 10s 1m ./bin/app <args>; echo "exit=$?"`.
Check the output and the exit code (124 or 137 means it hung, often waiting on
stdin: try `</dev/null`). Try bad input and `--help`. Run in a temp directory so
you don't leave files behind.

## Servers and APIs

Start the server in the background (or in a tmux session) on a free port, under
an upper-bound limit: `timeout -k 10s 15m <server> ><NOTES>/server.log 2>&1 &`
(not in the work tree, where the log would be left uncommitted). Wait until
it is ready by polling a health endpoint a bounded number of times, then exercise
the endpoints with `curl -sS -i --max-time 10`. Check the status codes, bodies and
logs, including error cases. Stop the server when you are done; don't rely on the
limit to do it.

## Web UIs

If browser automation tools are available, open the page, follow the user flow
and take screenshots as evidence. If not, check the server-rendered output and the
API calls with curl, and list the visual checks a human should do.

## Libraries

Write a tiny throwaway program or script outside the repo (or in a temp
directory) that uses the public API the way the issue describes, and run it.
Don't commit it.
