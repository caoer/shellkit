package mcp

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The tmux step's interpreter, run under bash against stub herdr and tmux
// binaries that log their argv, on a PATH holding nothing else but the
// coreutils it calls.

const stubHerdr = `
echo "herdr $*" >> "$STUB_DIR/log"
if [[ $STUB_HERDR == down ]]; then
  echo '{"id":"cli:request","error":{"code":"server_not_running","message":"no herdr server is running"}}' >&2
  exit 1
fi
case "$1 $2" in
  "workspace list")
    objs=""
    for f in "$STUB_DIR"/ws.*; do
      [[ -e $f ]] || continue
      id=${f##*.}
      objs+="${objs:+,}{\"active_tab_id\":\"$id:t1\",\"label\":\"$(<"$f")\",\"pane_count\":1,\"workspace_id\":\"$id\"}"
    done
    printf '{"id":"cli:workspace:list","result":{"type":"workspace_list","workspaces":[%s]}}\n' "$objs" ;;
  "workspace create")
    while (( $# )); do [[ $1 == --label ]] && label=$2; shift; done
    n=$(ls "$STUB_DIR" | grep -c '^ws\.' || true); id="w$((n + 7))"
    printf '%s' "$label" > "$STUB_DIR/ws.$id"
    printf '{"id":"cli:workspace:create","result":{"root_pane":{"pane_id":"%s:p1","scroll":{"viewport_rows":40},"workspace_id":"%s"},"tab":{"label":"1","tab_id":"%s:t1","workspace_id":"%s"},"type":"workspace_created","workspace":{"label":"%s","workspace_id":"%s"}}}\n' "$id" "$id" "$id" "$id" "$label" "$id" ;;
  "workspace close") rm -f "$STUB_DIR/ws.$3" ;;
  "pane list")
    printf '{"id":"cli:pane:list","result":{"panes":[{"pane_id":"%s:p1","scroll":{"viewport_rows":40},"workspace_id":"%s"}],"type":"pane_list"}}\n' "$4" "$4" ;;
  "pane read") echo "hello from herdr" ;;
  *) echo '{"id":"cli:request","result":{}}' ;;
esac
`

const stubTmux = `
echo "tmux $*" >> "$STUB_DIR/log"
case $1 in
  has-session)  [[ -e $STUB_DIR/tmux.${3#=} ]] ;;
  new-session)  touch "$STUB_DIR/tmux.$5" ;;
  kill-session) rm -f "$STUB_DIR/tmux.${3#=}" ;;
  capture-pane) echo "hello from tmux" ;;
  load-buffer)  cat >/dev/null ;;
esac
`

type backendHost struct {
	herdr string // "up", "down" (installed, server not answering), "absent"
	tmux  bool
}

type interpRun struct {
	log     string
	outputs map[string]string
	stderr  string
	exit    int
	state   string
}

func newBackendHost(t *testing.T, h backendHost) (bin, state string) {
	t.Helper()
	root := t.TempDir()
	bin = filepath.Join(root, "bin")
	state = filepath.Join(root, "state")
	for _, d := range []string{bin, state} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not on PATH")
	}
	for _, tool := range []string{"bash", "base64", "timeout", "grep", "mktemp", "sleep", "cat", "rm", "ls", "touch"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s not on PATH", tool)
		}
		if err := os.Symlink(p, filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!"+bash+"\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if h.herdr != "absent" {
		stub("herdr", stubHerdr)
	}
	if h.tmux {
		stub("tmux", stubTmux)
	}
	return bin, state
}

func runInterp(t *testing.T, h backendHost, bin, state, session, verbScript string) interpRun {
	t.Helper()
	verbs, err := ParseVerbScript(verbScript)
	if err != nil {
		t.Fatal(err)
	}
	body, err := buildTmuxBody(session, "testnonce1234", verbs)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(state, "OUTPUT")
	_ = os.Remove(out)
	_ = os.Remove(filepath.Join(state, "log"))
	cmd := exec.Command(filepath.Join(bin, "bash"), "-c", body)
	cmd.Dir = state
	cmd.Env = []string{
		"PATH=" + bin, "HOME=" + state, "TMPDIR=" + state, "OUTPUT=" + out,
		"STUB_DIR=" + state, "STUB_HERDR=" + h.herdr,
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err = cmd.Run()
	r := interpRun{stderr: stderr.String(), state: state}
	if ee, ok := err.(*exec.ExitError); ok {
		r.exit = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	logb, _ := os.ReadFile(filepath.Join(state, "log"))
	r.log = string(logb)
	outb, _ := os.ReadFile(out)
	r.outputs = ParseOutputs(string(outb))
	return r
}

func (r interpRun) mustLog(t *testing.T, want string) {
	t.Helper()
	if !strings.Contains(r.log, want) {
		t.Errorf("call %q missing; calls:\n%s", want, r.log)
	}
}

func (r interpRun) mustNotLog(t *testing.T, call string) {
	t.Helper()
	if strings.Contains(r.log, call) {
		t.Errorf("unexpected call %q; calls:\n%s", call, r.log)
	}
}

func (r interpRun) mustOutput(t *testing.T, key, want string) {
	t.Helper()
	if got := r.outputs[key]; got != want {
		t.Errorf("$OUTPUT %s = %q, want %q (all: %v)", key, got, want, r.outputs)
	}
}

func TestTmuxStepOpensInHerdrWhenItAnswers(t *testing.T) {
	h := backendHost{herdr: "up", tmux: true}
	bin, state := newBackendHost(t, h)
	r := runInterp(t, h, bin, state, "s1", "spawn bash -l\nsend \"hi\\r\"\nkey C-c,Escape,BSpace,M-x,Home\nsnap\nexpect \"hello\" timeout=2s\n")
	if r.exit != 0 {
		t.Fatalf("exit %d, stderr: %s", r.exit, r.stderr)
	}
	r.mustLog(t, "herdr workspace create --label shellkit:s1 --cwd "+state+" --no-focus")
	r.mustLog(t, "herdr pane run w7:p1 bash "+state+"/shellkit-spawn.")
	r.mustLog(t, "herdr pane send-text w7:p1 hi\r")
	for _, k := range []string{"ctrl+c", "esc", "backspace", "alt+x"} {
		r.mustLog(t, "herdr pane send-keys w7:p1 "+k)
	}
	r.mustLog(t, "herdr pane send-text w7:p1 \x1b[H")
	r.mustNotLog(t, "tmux new-session")
	r.mustNotLog(t, "herdr workspace close")
	r.mustOutput(t, "backend", "herdr")
	r.mustOutput(t, "herdr_workspace", "w7")
	r.mustOutput(t, "herdr_pane", "w7:p1")
	snap, _ := base64.StdEncoding.DecodeString(r.outputs["snap.3"])
	if !strings.Contains(string(snap), "hello from herdr") {
		t.Errorf("snap.3 = %q, want the herdr pane read", snap)
	}
	scripts, _ := filepath.Glob(filepath.Join(state, "shellkit-spawn.*"))
	if len(scripts) != 1 {
		t.Fatalf("spawn scripts: %v", scripts)
	}
	src, _ := os.ReadFile(scripts[0])
	if string(src) != "rm -f -- \"$0\"\nexec bash -l\n" {
		t.Errorf("spawn script = %q", src)
	}
}

func TestTmuxStepFallsBackToTmuxWithoutAnAnsweringHerdr(t *testing.T) {
	for _, herdr := range []string{"absent", "down"} {
		t.Run("herdr "+herdr, func(t *testing.T) {
			h := backendHost{herdr: herdr, tmux: true}
			bin, state := newBackendHost(t, h)
			r := runInterp(t, h, bin, state, "s1", "spawn bash\nsend \"hi\\r\"\nkey C-c\nsnap\n")
			if r.exit != 0 {
				t.Fatalf("exit %d, stderr: %s", r.exit, r.stderr)
			}
			r.mustLog(t, "tmux new-session -d -A -s s1 -- bash")
			r.mustLog(t, "tmux set-option -w -t =s1: remain-on-exit on")
			r.mustLog(t, "tmux paste-buffer -d -t =s1:")
			r.mustLog(t, "tmux send-keys -t =s1: -- C-c")
			r.mustNotLog(t, "herdr workspace create")
			r.mustNotLog(t, "tmux kill-session")
			r.mustOutput(t, "backend", "tmux")
			r.mustOutput(t, "tmux_session", "s1")
		})
	}
}

func TestTmuxStepKeepsAnOpenSessionWhereItIs(t *testing.T) {
	t.Run("herdr workspace from an earlier step", func(t *testing.T) {
		h := backendHost{herdr: "up", tmux: true}
		bin, state := newBackendHost(t, h)
		if r := runInterp(t, h, bin, state, "s1", "spawn bash\n"); r.exit != 0 {
			t.Fatalf("first step exit %d: %s", r.exit, r.stderr)
		}
		r := runInterp(t, h, bin, state, "s1", "spawn bash\nsnap\n")
		if r.exit != 0 {
			t.Fatalf("exit %d, stderr: %s", r.exit, r.stderr)
		}
		r.mustNotLog(t, "herdr workspace create")
		r.mustNotLog(t, "herdr pane run")
		r.mustOutput(t, "herdr_pane", "w7:p1")
	})
	t.Run("tmux session opened while herdr was down", func(t *testing.T) {
		h := backendHost{herdr: "up", tmux: true}
		bin, state := newBackendHost(t, h)
		if err := os.WriteFile(filepath.Join(state, "tmux.s1"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		r := runInterp(t, h, bin, state, "s1", "spawn bash\nsend \"hi\\r\"\n")
		if r.exit != 0 {
			t.Fatalf("exit %d, stderr: %s", r.exit, r.stderr)
		}
		r.mustNotLog(t, "herdr workspace create")
		r.mustNotLog(t, "tmux new-session")
		r.mustLog(t, "tmux paste-buffer -d -t =s1:")
		r.mustOutput(t, "backend", "tmux")
	})
}

func TestTmuxStepKillClosesTheHerdrWorkspace(t *testing.T) {
	h := backendHost{herdr: "up", tmux: true}
	bin, state := newBackendHost(t, h)
	if r := runInterp(t, h, bin, state, "s1", "spawn bash\n"); r.exit != 0 {
		t.Fatalf("spawn exit %d: %s", r.exit, r.stderr)
	}
	r := runInterp(t, h, bin, state, "s1", "kill\nkill\n")
	if r.exit != 0 {
		t.Fatalf("exit %d, stderr: %s", r.exit, r.stderr)
	}
	if n := strings.Count(r.log, "herdr workspace close w7"); n != 1 {
		t.Errorf("workspace close calls = %d, want 1; calls:\n%s", n, r.log)
	}
}

func TestTmuxStepVerbWithoutSessionFails(t *testing.T) {
	h := backendHost{herdr: "up", tmux: true}
	bin, state := newBackendHost(t, h)
	r := runInterp(t, h, bin, state, "s1", "send \"hi\\r\"\n")
	if r.exit != 1 || !strings.Contains(r.stderr, "no session 's1' open in herdr or tmux") {
		t.Errorf("exit %d stderr %q, want exit 1 naming the missing session", r.exit, r.stderr)
	}
}
