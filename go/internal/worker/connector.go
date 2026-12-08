package worker

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// connectorSpec is (command, extra_env, cwd) for the platform connector child.
type connectorSpec struct {
	command []string
	env     []string
	cwd     string
}

// connectorProcess tracks one spawned connector child.
type connectorProcess struct {
	cmd  *exec.Cmd
	tree *processTree
	done chan struct{}

	mu   sync.Mutex
	code int
	gone bool
}

func (p *connectorProcess) finished() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *connectorProcess) exitCode() (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.code, p.gone
}

// connectorCommand mirrors _connector_command. It returns nil when the platform
// is unknown or its connector entry file is missing, and a spec with an empty
// command when the platform uses a Control Plane managed transport (Messenger).
func (w *Worker) connectorCommand() *connectorSpec {
	authDir := w.cfg.AuthDir()
	_ = os.MkdirAll(authDir, 0o755)
	mediaDir := w.cfg.MediaDir()
	_ = os.MkdirAll(mediaDir, 0o755)

	switch w.st.platform {
	case "zalo":
		if w.zaloTokenMode() {
			// The HTTPS Bot API needs no browser connector; the worker polls the
			// official API instead of launching zca-js.
			return &connectorSpec{cwd: filepath.Join(w.cfg.BotRoot, "workers", "zalo")}
		}
		root := filepath.Join(w.cfg.BotRoot, "workers", "zalo", "zalo-js")
		entry := filepath.Join(root, "zalo_web_server.mjs")
		if !isFile(entry) {
			return nil
		}
		args := []string{entry}
		if strings.TrimSpace(os.Getenv("HTTPS_PROXY")) != "" || strings.TrimSpace(os.Getenv("HTTP_PROXY")) != "" {
			args = []string{"--use-env-proxy", entry}
		}
		return &connectorSpec{
			command: append([]string{"node"}, args...),
			env: []string{
				"ZALO_JS_PORT=" + strconv.Itoa(w.cfg.WorkerPort()+1),
				"ZALO_SESSION_PATH=" + filepath.Join(authDir, "zalo_session.json"),
				"ZALO_QR_PATH=" + filepath.Join(authDir, "qr.png"),
				"ZALO_MEDIA_DIR=" + mediaDir,
				"ZALO_CONTROL_PLANE_URL=" + w.controlPlaneURL + "/api/webhooks/zalo",
				"ZALO_INSTANCE_ID=" + w.st.instanceID,
			},
			cwd: root,
		}

	case "whatsapp":
		// WhatsApp is served by the shared GOWA gateway: the Control Plane owns
		// that process, the worker only drives its REST API, and GOWA delivers
		// inbound messages to the Control Plane webhook. No per-bot child.
		return &connectorSpec{cwd: filepath.Join(w.cfg.BotRoot, "workers", "whatsapp")}

	case "messenger":
		// Messenger uses the Graph API: the page token is a Control Plane
		// secret, so there is no long-running child process to spawn.
		return &connectorSpec{cwd: filepath.Join(w.cfg.BotRoot, "workers", "messenger")}
	}
	return nil
}

// startConnector mirrors _start_connector.
func (w *Worker) startConnector() {
	w.st.setStartup(20, "Đang mở tiến trình connector nền tảng")
	spec := w.connectorCommand()
	if spec == nil {
		w.st.setLastError("Không tìm thấy connector của nền tảng.")
		w.st.setStartup(20, "Không tìm thấy connector của nền tảng")
		return
	}
	if len(spec.command) == 0 {
		// Platform uses a control-plane-managed transport (Messenger Graph API,
		// WhatsApp through the shared GOWA gateway).
		if w.st.platform == "zalo" && w.zaloTokenMode() {
			w.st.setStartup(70, "Đang kết nối Zalo Bot API (HTTPS)")
			go w.runZaloBotConnector()
			return
		}
		if w.st.platform == "messenger" {
			w.st.setConnectorReady(true)
			w.st.setStartup(70, "Đang kết nối nền tảng (Graph API)")
		} else {
			w.st.setStartup(45, "Đang kết nối GOWA")
			// Create the device slot if needed and always re-point its webhook at
			// this Control Plane: the webhook is what feeds inbound messages, so a
			// device that survived a database reset must be re-registered.
			go func() {
				ctx, cancel := gowaContext(15)
				defer cancel()
				if err := w.ensureGOWADevice(ctx); err != nil {
					w.logf("gowa device setup: %v", err)
				}
			}()
		}
		return
	}

	env := os.Environ()
	env = append(env, spec.env...)
	env = append(env,
		"BOT_INSTANCE_ID="+w.st.instanceID,
		"BOT_ROOT="+w.cfg.BotRoot,
		"BOT_PORT="+strconv.Itoa(w.st.port),
		"PYTHONIOENCODING=utf-8",
		"PYTHONUTF8=1",
	)

	logDir := w.cfg.LogDir()
	_ = os.MkdirAll(logDir, 0o755)
	logFile, err := os.OpenFile(
		filepath.Join(logDir, "connector.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644,
	)
	if err != nil {
		w.st.setLastError("Không spawn được connector: " + err.Error())
		w.st.setStartup(20, "Không mở được connector nền tảng")
		return
	}

	command := exec.Command(spec.command[0], spec.command[1:]...) // #nosec G204 - built from config only
	command.Dir = spec.cwd
	command.Env = env
	command.Stdout = logFile
	command.Stderr = logFile
	configureChildProcess(command)

	tree := newProcessTree()
	if err := command.Start(); err != nil {
		tree.close()
		_ = logFile.Close()
		w.st.setLastError("Không spawn được connector: " + err.Error())
		w.st.setStartup(20, "Không mở được connector nền tảng")
		w.logf("connector spawn lỗi: %v", err)
		return
	}
	// Put the connector in the kill-on-close job before it can spawn Chromium:
	// descendants started afterwards inherit the job.
	if err := tree.attach(command.Process.Pid); err != nil {
		w.logf("không gắn được connector vào job object: %v", err)
		tree.close()
		tree = nil
	}

	process := &connectorProcess{cmd: command, tree: tree, done: make(chan struct{})}
	go func() {
		waitErr := command.Wait()
		code := 0
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}
		process.mu.Lock()
		process.code = code
		process.gone = true
		process.mu.Unlock()
		// Closing the job kills any Chromium/Node descendants the connector left
		// behind when it exited on its own.
		tree.close()
		_ = logFile.Close()
		close(process.done)
	}()

	w.connMu.Lock()
	w.connector = process
	w.connMu.Unlock()

	w.st.setStartup(40, "Đã mở connector, đang chờ cổng kết nối")
	w.logf("đã mở connector %s (pid %d)", spec.command[0], command.Process.Pid)

	if w.st.platform == "zalo" || w.st.platform == "whatsapp" {
		w.st.setConnectorBase(fmt.Sprintf("http://127.0.0.1:%d", w.cfg.WorkerPort()+1))
	} else {
		w.st.setConnectorBase("")
	}
}

// stopConnector terminates the connector child tree and waits for it, falling
// back to a hard kill after the grace period (Popen.terminate/wait/kill).
func (w *Worker) stopConnector() {
	w.connMu.Lock()
	process := w.connector
	w.connector = nil
	w.connMu.Unlock()
	if process == nil {
		return
	}
	// Prefer the job object: it kills Node and every Chromium child at once.
	if process.tree == nil {
		_ = terminateProcessTree(process.cmd)
	} else if err := process.tree.terminate(); err != nil {
		w.logf("không terminate được job object: %v", err)
		_ = terminateProcessTree(process.cmd)
	}
	select {
	case <-process.done:
	case <-time.After(5 * time.Second):
		if process.cmd.Process != nil {
			_ = process.cmd.Process.Kill()
		}
		select {
		case <-process.done:
		case <-time.After(5 * time.Second):
		}
	}
	process.tree.close()
	w.logf("đã dừng connector")
}

// currentConnector returns the live child, if any.
func (w *Worker) currentConnector() *connectorProcess {
	w.connMu.Lock()
	defer w.connMu.Unlock()
	return w.connector
}

// connectorSupervisor mirrors _connector_supervisor: restart the child when it
// exits, with exponential backoff. A dead bridge stops login-state reporting, so
// a scan would never be detected.
func (w *Worker) connectorSupervisor() {
	backoff := 2.0
	for !w.st.isStopRequested() {
		time.Sleep(2 * time.Second)
		process := w.currentConnector()
		if process == nil || w.st.isStopRequested() {
			continue
		}
		if !process.finished() {
			backoff = 2.0
			continue
		}
		exitCode, _ := process.exitCode()
		w.logf(
			"[worker:%s] connector child exit %d; restart sau %.0fs",
			w.st.instanceID, exitCode, backoff,
		)
		w.st.setStartup(
			40,
			fmt.Sprintf("Connector dừng bất thường (mã %d), đang thử lại", exitCode),
		)
		time.Sleep(time.Duration(backoff * float64(time.Second)))
		if w.st.isStopRequested() {
			break
		}
		backoff *= 2
		if backoff > 30 {
			backoff = 30
		}
		w.stopConnector()
		w.startConnector()
	}
}
