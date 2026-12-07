package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/adedaryorh/release-delivery-platform/api/internal/platform"
)

func main() {
	cfg, e := platform.LoadConfig()
	if e != nil {
		log.Fatal(e)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	startup, cancel := context.WithTimeout(ctx, 15*time.Second)
	store, e := platform.OpenPostgres(startup, cfg.DatabaseURL)
	cancel()
	if e != nil {
		log.Fatal("database startup failed: ", e)
	}
	defer store.Close()
	app := &platform.App{Store: store, Config: cfg}
	if os.Getenv("WORKER_ONLY") == "true" {
		if e := app.RunWorker(ctx); e != nil && ctx.Err() == nil {
			log.Fatal(e)
		}
		return
	}
	if os.Getenv("RUN_WORKER") == "true" {
		go func() {
			if e := app.RunWorker(ctx); e != nil && ctx.Err() == nil {
				log.Printf("worker stopped: %v", e)
				stop()
			}
		}()
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	srv := &http.Server{Addr: ":" + port, Handler: app.Handler(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384}
	go func() {
		if e := srv.ListenAndServe(); e != nil && e != http.ErrServerClosed {
			log.Printf("server stopped: %v", e)
			stop()
		}
	}()
	<-ctx.Done()
	shutdown, c := context.WithTimeout(context.Background(), 10*time.Second)
	defer c()
	_ = srv.Shutdown(shutdown)
}
