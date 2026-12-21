package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"banktransfer/internal/api"
	"banktransfer/internal/currency"
	"banktransfer/internal/notify"
	"banktransfer/internal/service"
	"banktransfer/internal/store"
)

func main() {
	addr := listenAddr()
	timeout := envDuration("TRANSFER_TIMEOUT", 5*time.Second)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var (
		st         store.Store
		closeStore func()
	)
	if dsn := os.Getenv("DATABASE_URL"); dsn != "" {
		pg, err := store.OpenPostgres(ctx, dsn)
		if err != nil {
			log.Fatalf("postgres: %v", err)
		}
		st = pg
		closeStore = func() { _ = pg.Close() }
		log.Printf("store: postgres")
	} else {
		st = store.NewMemory()
		log.Printf("store: memory (set DATABASE_URL to use PostgreSQL)")
	}
	if closeStore != nil {
		defer closeStore()
	}

	email := notify.NewEmail(log.Default(), notify.SMTPConfigFromEnv())
	asyncNotify := notify.NewAsync(email, 128)
	asyncNotify.Start(ctx)

	svc := service.New(st, currency.DefaultTable(), asyncNotify, timeout)
	go svc.RunSweeper(ctx, time.Second)

	srv := &http.Server{
		Addr:              addr,
		Handler:           withLogging(api.NewMux(svc)),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      timeout + 15*time.Second,
		IdleTimeout:       time.Minute,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("shutdown: %v", err)
		}
	}()

	log.Printf("listening on %s", addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func listenAddr() string {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	if strings.HasPrefix(port, ":") {
		return port
	}
	return ":" + port
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		log.Fatalf("%s: %v", key, err)
	}
	return d
}

func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s %s", r.Method, r.URL.RequestURI(), time.Since(start).Round(time.Millisecond))
	})
}
