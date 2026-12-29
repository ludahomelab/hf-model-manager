// Command hf-model-manager serves the local model manager on a trusted LAN.
package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/download"
	"github.com/ludahomelab/hf-model-manager/internal/web"
)

func main() {
	var mask int
	if len(os.Args) > 1 && os.Args[1] == "container" {
		var err error
		mask, err = startContainer()
		if err != nil {
			log.Fatal(err)
		}
		os.Args = append(os.Args[:1], os.Args[2:]...)
	} else {
		// Capture the inherited mask before starting any workers.
		mask = syscall.Umask(0077)
		syscall.Umask(mask)
	}
	port := flag.Int("port", 18473, "HTTP port")
	host := flag.String("bind", "", "listen address (default all interfaces)")
	allowedHosts := flag.String("allowed-hosts", os.Getenv("ALLOWED_HOSTS"), "additional trusted hostnames, separated by commas (e.g. tower,tower.local)")
	data := flag.String("data", "/data", "private appdata mount")
	models := flag.String("models", "/models", "models mount")
	margin := flag.Int64("margin", download.DefaultMargin, "free space to retain in bytes")
	flag.Parse()
	if *port < 1 || *port > 65535 || *margin < 0 {
		log.Fatal("Check the port and storage margin.")
	}
	manager := download.NewRuntime(*data, *models, download.Options{Margin: *margin, Umask: os.FileMode(mask)})
	defer manager.Close()
	handler, err := web.NewServer(manager, *allowedHosts, *host, *port)
	if err != nil {
		log.Fatal(err)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(*host, strconv.Itoa(*port)))
	if err != nil {
		log.Fatalf("Cannot open HTTP port. Check the bind address and port: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := manager.Connect(); err != nil {
		log.Printf("Check storage mounts and retry from the browser: %v", err)
	}
	srv := &http.Server{
		Addr:                         listener.Addr().String(),
		Handler:                      handler,
		DisableGeneralOptionsHandler: true,
		ReadHeaderTimeout:            5 * time.Second,
		ReadTimeout:                  30 * time.Second,
		IdleTimeout:                  90 * time.Second,
		MaxHeaderBytes:               32 << 10,
		BaseContext:                  func(net.Listener) context.Context { return ctx },
	}
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		defer close(done)
		if err := srv.Shutdown(context.Background()); err != nil {
			log.Print(err)
		}
	}()
	log.Printf("UI on %s. Use a trusted network and set a password in Settings.", srv.Addr)
	if err := srv.Serve(listener); err != http.ErrServerClosed {
		log.Print(err)
		stop()
	}
	<-done
}
