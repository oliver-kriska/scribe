package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// gitnet.go bounds the git commands that touch the network (pull, push).
//
// Sync holds its lock while they run, so a hung network must not hold it
// forever: each gets a timeout. How the command is stopped depends on who
// runs scribe:
//
//   - Interactive (stdin is a terminal): git stays in scribe's process
//     group, so Ctrl-C reaches it as it always did and ssh or HTTPS
//     prompts still work. The timeout kills git alone.
//   - Scheduled (launchd, cron): git gets its own process group, so the
//     timeout kills it with every child (fetch, rebase, ssh, hooks).
//     Prompts are off (nobody can answer them). SIGINT, SIGTERM and
//     SIGHUP stop git the same way, and once the caller has cleaned up,
//     the signal is raised again so scribe still dies from it.

// stdinIsTerminal reports whether scribe runs interactively. A seam for
// tests, which force either mode.
var stdinIsTerminal = func() bool {
	_, err := unix.IoctlGetTermios(int(os.Stdin.Fd()), ioctlReadTermios)
	return err == nil
}

// defaultGitNetworkTimeout bounds one `git pull` or `git push`. A KB
// pull or push is small; minutes are plenty. SCRIBE_GIT_TIMEOUT
// overrides it.
const defaultGitNetworkTimeout = 5 * time.Minute

// gitNetworkTimeout is SCRIBE_GIT_TIMEOUT (a Go duration such as "15m")
// when it is set to a positive duration, else the default.
func gitNetworkTimeout() time.Duration {
	if v := strings.TrimSpace(os.Getenv("SCRIBE_GIT_TIMEOUT")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
		logMsg("git", "ignoring SCRIBE_GIT_TIMEOUT=%q: not a positive duration such as 15m", sanitizeLogLine(truncateBytes(v, 40)))
	}
	return defaultGitNetworkTimeout
}

// gitStoppedError is a network git command scribe stopped: its timeout
// fired or a signal arrived. Callers tell it apart from a git failure
// (auth, conflict) with errors.As, to word what happens next.
type gitStoppedError struct{ msg string }

func (e *gitStoppedError) Error() string { return e.msg }

// gitTimeoutError names the timeout and how to raise it.
func gitTimeoutError(what string, timeout time.Duration) error {
	return &gitStoppedError{fmt.Sprintf("%s timed out after %s (raise the limit with SCRIBE_GIT_TIMEOUT, e.g. SCRIBE_GIT_TIMEOUT=15m)", what, timeout)}
}

// gitWaitDelay is how long a finished or killed git's output may stay
// held open by a child before Wait gives up on it (a seam for tests).
var gitWaitDelay = 5 * time.Second

// gitNet is one bounded network git command: its deadline, its mode and,
// when scheduled, the signal handler. Call stop as soon as the command
// returns, before any cleanup, so a second signal kills scribe outright.
type gitNet struct {
	ctx       context.Context
	cancel    context.CancelFunc
	timeout   time.Duration
	scheduled bool

	sigCh    chan os.Signal
	done     chan struct{} // closed by stop: the watcher returns
	exited   chan struct{} // closed by the watcher on its way out
	stopOnce sync.Once
	mu       sync.Mutex
	sig      os.Signal
}

func startGitNet() *gitNet {
	g := &gitNet{timeout: gitNetworkTimeout(), scheduled: !stdinIsTerminal()}
	g.ctx, g.cancel = context.WithTimeout(context.Background(), g.timeout)
	if g.scheduled {
		// A signal scribe inherited as ignored (nohup, a background job
		// of a non-interactive shell) stays ignored: Notify would turn it
		// back on, and the caller asked for it not to stop scribe.
		var sigs []os.Signal
		for _, s := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
			if !signal.Ignored(s) {
				sigs = append(sigs, s)
			}
		}
		if len(sigs) == 0 {
			return g
		}
		g.sigCh = make(chan os.Signal, 1)
		g.done = make(chan struct{})
		g.exited = make(chan struct{})
		signal.Notify(g.sigCh, sigs...)
		go func() {
			defer close(g.exited)
			select {
			case s := <-g.sigCh:
				g.setSignal(s)
			case <-g.done:
			}
		}()
	}
	return g
}

func (g *gitNet) setSignal(s os.Signal) {
	g.mu.Lock()
	if g.sig == nil {
		g.sig = s
	}
	g.mu.Unlock()
	g.cancel()
}

// signal is the signal that stopped the command, or nil.
func (g *gitNet) signal() os.Signal {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sig
}

// killed reports whether the command was stopped by the timeout or a
// signal rather than ending on its own.
func (g *gitNet) killed() bool {
	return g.signal() != nil || errors.Is(g.ctx.Err(), context.DeadlineExceeded)
}

// killedErr says why the command was stopped.
func (g *gitNet) killedErr(what string) error {
	if s := g.signal(); s != nil {
		return &gitStoppedError{fmt.Sprintf("%s stopped by signal %s", what, s)}
	}
	return gitTimeoutError(what, g.timeout)
}

// stop ends signal handling: the default dispositions are back, so a
// later signal kills scribe at once. It waits for the watcher to exit,
// so killed() reads a settled answer, and a signal that arrived just
// before is still recorded.
func (g *gitNet) stop() {
	g.stopOnce.Do(func() {
		if g.sigCh == nil {
			return
		}
		signal.Stop(g.sigCh)
		close(g.done)
		<-g.exited
		select {
		case s := <-g.sigCh:
			g.setSignal(s)
		default:
		}
	})
}

// finish releases the deadline and, when a signal stopped the command,
// raises it again so scribe dies from it. Call it last, after the
// caller's cleanup (sentinel, locks) is done.
func (g *gitNet) finish() {
	g.stop()
	g.cancel()
	if s := g.signal(); s != nil {
		reraiseSignal(s)
	}
}

// reraiseSignal delivers sig to scribe with its default disposition. If
// the signal is ignored (SIGHUP under nohup), scribe exits anyway: the
// caller asked it to stop. A seam for tests.
var reraiseSignal = func(sig os.Signal) {
	s, ok := sig.(syscall.Signal)
	if !ok {
		os.Exit(1)
	}
	_ = syscall.Kill(os.Getpid(), s)
	time.Sleep(2 * time.Second)
	os.Exit(128 + int(s))
}

// command builds a bounded git command in dir. A nil gitNet builds an
// unbounded one (tests staging an interrupted pull).
func (g *gitNet) command(dir string, env []string, args ...string) *exec.Cmd {
	var cmd *exec.Cmd
	if g == nil {
		cmd = exec.Command("git", args...) //nolint:noctx // nil gitNet: unbounded on purpose
	} else {
		cmd = exec.CommandContext(g.ctx, "git", args...)
		cmd.WaitDelay = gitWaitDelay
	}
	cmd.Dir = dir
	if g != nil && g.scheduled {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		env = append(env, batchGitEnv(dir)...)
	}
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	return cmd
}

// batchGitEnv turns off credential prompts for a scheduled run: nobody
// can answer them, and a prompt waits until the timeout. A user's own
// GIT_SSH_COMMAND, GIT_SSH or core.sshCommand is kept.
func batchGitEnv(dir string) []string {
	env := []string{"GIT_TERMINAL_PROMPT=0"}
	if os.Getenv("GIT_SSH_COMMAND") == "" && os.Getenv("GIT_SSH") == "" &&
		runCmd(dir, "git", "config", "--get", "core.sshCommand") == "" {
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	return env
}

// gitCmdErr is cmd's Wait error, except that a git that exited 0 while a
// child still held its output (exec.ErrWaitDelay) succeeded.
func gitCmdErr(cmd *exec.Cmd, err error) error {
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		return nil
	}
	return err
}
