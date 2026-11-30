// Command fakecma serves the in-memory Managed Agents API of package fakecma over HTTP, for the CMA add-on's kind proof
// (hack/kind/cma): the add-on reaches it through ANTHROPIC_BASE_URL, as it would reach the real API. It is a test
// double: it checks no API key, keeps its sessions and agents in memory only, and answers each message with the fake's
// Echo agent ("echo: " and the text). It goes into a test image that nothing pushes, never into the add-on's image,
// which builds ./cmd/adapter alone.
//
// It listens on LISTEN_ADDR (default :8080), answers GET /healthz with 200 and every other path as the fake does, logs
// each request's method and path (never a header, so never the API key), and stops on SIGINT or SIGTERM.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
)

// shutdownTimeout bounds how long a stop waits for the requests in flight, once the fake has ended its event streams.
const shutdownTimeout = 10 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	err := run(ctx, os.Getenv, log)
	stop()
	if err != nil {
		log.Error("fakecma stopped", "error", err)
		os.Exit(1)
	}
}

// listenAddr is LISTEN_ADDR, or :8080 when it is unset.
func listenAddr(getenv func(string) string) string {
	if addr := getenv("LISTEN_ADDR"); addr != "" {
		return addr
	}
	return ":8080"
}

// run listens on the address getenv names and serves the fake there until ctx ends.
func run(ctx context.Context, getenv func(string) string, log *slog.Logger) error {
	addr := listenAddr(getenv)
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on LISTEN_ADDR %q: %w", addr, err)
	}
	return serve(ctx, ln, log)
}

// serve serves a new fake on ln until ctx ends, then closes the fake, which ends its open event streams, and shuts the
// server down. It returns nil after a stop, and the server's error if it fails before one.
func serve(ctx context.Context, ln net.Listener, log *slog.Logger) error {
	fake := fakecma.New()
	srv := &http.Server{Handler: handler(fake, log), ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	log.Info("fakecma listening", "addr", ln.Addr().String())
	select {
	case err := <-served:
		fake.Close()
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	// The fake first: Shutdown waits for the handlers, and a stream's handler returns only once its stream ends.
	fake.Close()
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		return fmt.Errorf("shut down: %w", err)
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	log.Info("fakecma stopped")
	return nil
}

// handler answers /healthz itself and hands every other request to fake, after logging its method and path.
func handler(fake http.Handler, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		log.Info("request", "method", r.Method, "path", r.URL.Path)
		fake.ServeHTTP(w, r)
	})
	return mux
}
