package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// herdrLabelPrefix names the herdr workspace that holds a tmux-step session:
// session "build" lives in the workspace labelled "shellkit:build".
const herdrLabelPrefix = "shellkit:"

// GenerateInterp returns the remote bash interpreter for one tmux step. The
// interpreter picks the backend on the remote host: a session already open in
// herdr or tmux stays where it is; a new one opens in herdr when the user's
// default herdr server answers, in tmux only when it does not.
func GenerateInterp(session, nonce, verbDelimiter string) string {
	var b strings.Builder

	label := herdrLabelPrefix + session

	fmt.Fprintf(&b, "set -euo pipefail\n")
	fmt.Fprintf(&b, "set +o functrace\n")
	fmt.Fprintf(&b, "trap - DEBUG\n")
	fmt.Fprintf(&b, "SESS=%s\n", shellEscape(session))
	fmt.Fprintf(&b, "LABEL=%s\n", shellEscape(label))
	fmt.Fprintf(&b, "LABEL_JSON=%s\n", shellEscape(jsonString(label)))
	fmt.Fprintf(&b, "POLL_S=0.2\n")
	fmt.Fprintf(&b, "OUTPUT_FILE=\"$OUTPUT\"\n")
	fmt.Fprintf(&b, "# nonce: %s\n", nonce)

	fmt.Fprintf(&b, "if ! echo x | base64 -w0 >/dev/null 2>&1; then\n")
	fmt.Fprintf(&b, "  echo 'FATAL: base64 -w0 not supported (GNU coreutils required)' >&2\n")
	fmt.Fprintf(&b, "  exit 2\n")
	fmt.Fprintf(&b, "fi\n")

	b.WriteString(interpBody)
	fmt.Fprintf(&b, "done <<'%s'\n", verbDelimiter)
	return b.String()
}

// jsonString is s as herdr's compact JSON writes it (no HTML escaping), so the
// interpreter can find the label in `herdr workspace list` by plain substring.
func jsonString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}

const interpBody = `
decode_b64() { printf '%s' "$1" | base64 -d; }

# herdr answers: its CLI reaches the default server at ~/.config/herdr/herdr.sock
# (found from HOME on a non-login ssh). The CLI never starts a server.
HERDR_UP=0
if command -v herdr >/dev/null 2>&1 && timeout 10 herdr workspace list >/dev/null 2>&1; then
  HERDR_UP=1
fi
BACKEND=""
WS=""
PANE=""

# json_str KEY TEXT: the first string value of KEY in compact JSON TEXT.
json_str() {
  local v=${2#*\"$1\":\"}
  [[ $v != "$2" ]] || return 1
  printf '%s' "${v%%\"*}"
}

# herdr_find: set WS and PANE to the workspace labelled $LABEL and its pane.
# Array elements are split at '},{"', which cannot occur inside a JSON string.
herdr_find() {
  local list line
  list=$(herdr workspace list 2>/dev/null) || return 1
  list=${list//'},{"'/$'}\n{"'}
  while IFS= read -r line; do
    [[ $line == *"\"label\":$LABEL_JSON"* ]] || continue
    WS=$(json_str workspace_id "$line") || return 1
    PANE=$(json_str pane_id "$(herdr pane list --workspace "$WS")") || return 1
    return 0
  done <<<"$list"
  return 1
}

report() {
  printf 'backend=%s\n' "$BACKEND" >> "$OUTPUT_FILE"
  if [[ $BACKEND == herdr ]]; then
    printf 'herdr_workspace=%s\nherdr_pane=%s\n' "$WS" "$PANE" >> "$OUTPUT_FILE"
  else
    printf 'tmux_session=%s\n' "$SESS" >> "$OUTPUT_FILE"
  fi
}

# resolve: find the open session, herdr first, then tmux.
resolve() {
  [[ -n $BACKEND ]] && return 0
  if (( HERDR_UP )) && herdr_find; then
    BACKEND=herdr
  elif command -v tmux >/dev/null 2>&1 && tmux has-session -t "=$SESS" 2>/dev/null; then
    BACKEND=tmux
  else
    return 1
  fi
  report
}

need() {
  resolve && return 0
  echo "no session '$SESS' open in herdr or tmux on this host — spawn it first" >&2
  exit 1
}

do_spawn() {
  local args_b64=$1
  mapfile -d '' -t cmd_args < <(decode_b64 "$args_b64")
  resolve && return 0
  if (( HERDR_UP )); then
    local out script
    out=$(herdr workspace create --label "$LABEL" --cwd "$PWD" --no-focus)
    WS=$(json_str workspace_id "$out")
    PANE=$(json_str pane_id "$out")
    # The pane shell runs a script, so the typed line holds no caller text
    # for a later expect to match.
    script=$(mktemp "${TMPDIR:-/tmp}/shellkit-spawn.XXXXXX")
    { printf 'rm -f -- "$0"\nexec'; printf ' %q' "${cmd_args[@]}"; printf '\n'; } > "$script"
    herdr pane run "$PANE" "bash $(printf '%q' "$script")" >/dev/null
    BACKEND=herdr
  else
    tmux new-session -d -A -s "$SESS" -- "${cmd_args[@]}"
    tmux set-option -w -t "=$SESS:" remain-on-exit on >/dev/null
    BACKEND=tmux
  fi
  report
}

do_send() {
  local data
  need
  if [[ $BACKEND == herdr ]]; then
    data=$(decode_b64 "$1"; printf x)
    herdr pane send-text "$PANE" "${data%x}" >/dev/null
  else
    decode_b64 "$1" | tmux load-buffer -
    tmux paste-buffer -d -t "=$SESS:"
  fi
}

# herdr_key NAME: the herdr key name for a tmux key name the parser allows.
herdr_key() {
  case $1 in
    Enter|C-m) printf enter ;;
    Escape)    printf esc ;;
    BSpace)    printf backspace ;;
    BTab)      printf shift+tab ;;
    C-?)       printf 'ctrl+%s' "${1#C-}" ;;
    M-?)       printf 'alt+%s' "${1#M-}" ;;
    *)         printf '%s' "${1,,}" ;;
  esac
}

do_key() {
  local k
  need
  for k in "$@"; do
    if [[ $BACKEND == tmux ]]; then
      tmux send-keys -t "=$SESS:" -- "$k"
      continue
    fi
    case $k in
      Home)            herdr pane send-text "$PANE" $'\e[H' ;;
      End)             herdr pane send-text "$PANE" $'\e[F' ;;
      PPage|PageUp)    herdr pane send-text "$PANE" $'\e[5~' ;;
      NPage|PageDown)  herdr pane send-text "$PANE" $'\e[6~' ;;
      IC|Insert)       herdr pane send-text "$PANE" $'\e[2~' ;;
      DC|Delete)       herdr pane send-text "$PANE" $'\e[3~' ;;
      *)               herdr pane send-keys "$PANE" "$(herdr_key "$k")" ;;
    esac >/dev/null
  done
}

# capture LINES: the last LINES lines of the session pane, wrapped lines joined.
capture() {
  if [[ $BACKEND == herdr ]]; then
    herdr pane read "$PANE" --source recent-unwrapped --lines "$1"
  else
    tmux capture-pane -t "=$SESS:" -p -J -S "-$1"
  fi
}

do_snap() {
  local pos=$1 lines=${2:-200}
  local content
  need
  content=$(capture "$lines" | base64 -w0)
  printf 'snap.%s=%s\n' "$pos" "$content" >> "$OUTPUT_FILE"
}

do_expect() {
  local pos=$1 pattern=$2 timeout=${3:-30} soft=${4:-0}
  local deadline=$(( SECONDS + timeout ))
  local content
  need
  while (( SECONDS < deadline )); do
    if content=$(capture 200 2>/dev/null) && grep -qE -- "$pattern" <<<"$content"; then
      if (( soft )); then
        printf 'match.%s=true\n' "$pos" >> "$OUTPUT_FILE"
      fi
      return 0
    fi
    sleep "$POLL_S"
  done
  if (( soft )); then
    printf 'match.%s=false\n' "$pos" >> "$OUTPUT_FILE"
    return 0
  fi
  local snap; snap=$(capture 200 2>/dev/null | base64 -w0 || true)
  printf 'expect_failed.%s=%s\n' "$pos" "$snap" >> "$OUTPUT_FILE"
  printf 'expect_failed.%s.pattern=%s\n' "$pos" "$pattern" >> "$OUTPUT_FILE"
  return 1
}

# do_kill closes the session wherever it is open; a session lives until then.
do_kill() {
  if (( HERDR_UP )) && herdr_find; then
    herdr workspace close "$WS" >/dev/null
  fi
  if command -v tmux >/dev/null 2>&1; then
    tmux kill-session -t "=$SESS" 2>/dev/null || true
  fi
  BACKEND=""
  WS=""
  PANE=""
}

pos=0
while IFS= read -r line; do
  [[ -z $line ]] && continue
  verb=${line%% *}
  rest=${line#"$verb"}; rest=${rest# }
  case "$verb" in
    spawn_b64) do_spawn "$rest" ;;
    send_b64)  do_send "$rest" ;;
    key)       do_key $rest ;;
    snap)      lines=${rest##*lines=}
               [[ $lines == "$rest" ]] && lines=""
               do_snap "$pos" "${lines:-200}" ;;
    expect)    pat_b64=${rest%% *}; tmo=${rest##* }
               pat=$(decode_b64 "$pat_b64")
               do_expect "$pos" "$pat" "$tmo" 0 ;;
    expect_q)  pat_b64=${rest%% *}; tmo=${rest##* }
               pat=$(decode_b64 "$pat_b64")
               do_expect "$pos" "$pat" "$tmo" 1 ;;
    kill)      do_kill ;;
    sleep)     sleep "$rest" ;;
    *)         echo "unknown verb: $verb" >&2; exit 2 ;;
  esac
  pos=$((pos+1))
`
