package worker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"botcontrolplane/internal/instancecfg"
)

// Worker is one cp-worker process: it owns the instance state, the connector
// child, and the HTTP contract server.
type Worker struct {
	cfg *instancecfg.Config
	st  *state
	log *fileLogger

	controlPlaneURL    string
	publicMediaBaseURL string

	connMu    sync.Mutex
	connector *connectorProcess

	sendMu    sync.Mutex
	sendLocks map[string]*sendLock
	sent      map[string]sentEntry

	loginGen atomic.Int64

	// Messenger Page tokens are short-lived; a stored token is not proof of a
	// working session, so the observer re-validates it against Graph.
	messengerMu               sync.Mutex
	messengerCheckedAt        time.Time
	messengerKnown            bool
	messengerAlive            bool
	messengerTokenValue       string
	messengerVerifiedPageID   string
	messengerVerifiedPageName string
}

// New builds a worker for a validated instance configuration. The listening port
// is resolved by the caller (--port, then BOT_PORT, then bot.json).
func New(cfg *instancecfg.Config, port int) *Worker {
	controlPlaneURL := envOr("CONTROL_PLANE_INTERNAL_URL", "http://127.0.0.1:3000")
	return &Worker{
		cfg:                cfg,
		st:                 newState(cfg, port),
		controlPlaneURL:    controlPlaneURL,
		publicMediaBaseURL: strings.TrimRight(envOr("PUBLIC_WEBHOOK_BASE_URL", controlPlaneURL), "/"),
	}
}

// logf writes one worker.log line; it is safe before the logger is opened.
func (w *Worker) logf(format string, args ...any) { w.log.printf(format, args...) }

// restoreWhatsAppQR keeps the last pairing QR visible across a worker restart.
// GOWA rotates it within a few seconds, but hiding the image while the first
// refresh is in flight made the modal look as if the QR had disappeared.
func (w *Worker) restoreWhatsAppQR() {
	if w.st.platform != "whatsapp" {
		return
	}
	qrPath := filepath.Join(w.cfg.AuthDir(), "qr.png")
	info, err := os.Stat(qrPath)
	if err != nil || info.IsDir() || time.Since(info.ModTime()) > 10*time.Minute {
		return
	}
	readyAt := float64(info.ModTime().Unix())
	expiresAt := readyAt + gowaDefaultQRTTL
	w.st.mutate(func(current *state) {
		current.qrReadyAt = &readyAt
		current.qrExpiresAt = &expiresAt
		current.qrMtime = &readyAt
	})
	w.st.setLogin("waiting_qr", nil)
}

// Run starts the connector, serves the HTTP contract, and blocks until POST
// /stop or a termination signal. It returns the process exit code.
func (w *Worker) Run() int {
	logDir := w.cfg.LogDir()
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "Không tạo được thư mục log %s: %v\n", logDir, err)
	}
	logger, err := openFileLogger(filepath.Join(logDir, "worker.log"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Không mở được worker.log: %v\n", err)
	} else {
		w.log = logger
		defer w.log.close()
	}

	w.st.setStartup(10, "Đã nạp cấu hình instance")
	w.restoreWhatsAppQR()
	w.startConnector()

	address := fmt.Sprintf("127.0.0.1:%d", w.st.port)
	listener, listenErr := net.Listen("tcp", address)
	if listenErr != nil {
		fmt.Fprintf(os.Stderr, "Không mở được cổng worker %s: %v\n", address, listenErr)
		w.logf("không mở được cổng worker %s: %v", address, listenErr)
		w.stopConnector()
		return 2
	}

	server := &http.Server{
		Handler:           http.HandlerFunc(w.handleHTTP),
		ReadHeaderTimeout: 10 * time.Second,
	}

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		<-signals
		w.st.requestStop()
	}()

	go func() {
		if serveErr := server.Serve(listener); serveErr != nil &&
			!errors.Is(serveErr, http.ErrServerClosed) {
			w.logf("worker server dừng: %v", serveErr)
		}
	}()
	go w.observerLoop()
	go w.connectorSupervisor()

	// The Bot Manager captures stdout into worker.log, so the banner is printed
	// exactly once here (as the Python worker does).
	fmt.Fprintf(
		os.Stdout,
		"[worker:%s] connector worker sẵn sàng tại http://127.0.0.1:%d (%s)\n",
		w.st.instanceID, w.st.port, w.st.platform,
	)
	w.logf(
		"worker khởi động: instance=%s platform=%s port=%d",
		w.st.instanceID, w.st.platform, w.st.port,
	)

	<-w.st.stopped()

	w.stopConnector()
	shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = server.Shutdown(shutdownContext)
	cancel()
	_ = server.Close()
	// The Bot Manager creates auth/.lock before spawning; the worker removes it
	// on a clean exit like the Python worker's finally block.
	_ = os.Remove(filepath.Join(w.cfg.AuthDir(), ".lock"))
	w.logf("[worker:%s] đã dừng", w.st.instanceID)
	return 0
}

// observerLoop mirrors _observer_loop: wait for the connector port, then keep
// login_status fresh every two seconds.
func (w *Worker) observerLoop() {
	deadline := time.Now().Add(connectorBootTimeout)
	for !w.st.isStopRequested() && time.Now().Before(deadline) {
		w.observe()
		if w.st.isConnectorReady() {
			w.st.setStartup(70, "Đang kết nối phiên đăng nhập nền tảng")
			break
		}
		time.Sleep(time.Second)
	}

	if !w.st.isStopRequested() {
		w.st.setActivity("running")
		if w.st.isConnectorReady() {
			w.st.setStartup(100, "Đã khởi động")
		} else {
			w.st.setStartup(95, "Đã hết thời gian chờ connector nền tảng")
		}
	}

	for !w.st.isStopRequested() {
		w.observe()
		w.st.mutate(func(current *state) {
			current.lastHeartbeatAt = nowSeconds()
		})
		time.Sleep(observeInterval)
	}
}
