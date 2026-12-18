package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"navbargo/internal/nav"
)

func setting(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(args []string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return runContext(ctx, args)
}

func runContext(parent context.Context, args []string) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if len(args) == 0 {
		args = []string{"serve"}
	}
	switch args[0] {
	case "serve":
		if len(args) != 1 {
			return errors.New("usage: navbargo serve")
		}
	case "owner", "backup":
		if len(args) != 2 {
			return fmt.Errorf("usage: navbargo %s VALUE", args[0])
		}
	default:
		return errors.New("usage: navbargo [serve | owner USERNAME | backup PATH]")
	}

	store, err := nav.Open(ctx, setting("NAVBARGO_DATA_DIR", "data"))
	if err != nil {
		return err
	}
	defer store.Close()

	switch args[0] {
	case "owner":
		password, err := io.ReadAll(io.LimitReader(os.Stdin, 1028))
		if err != nil {
			return err
		}
		if err := store.SetOwner(ctx, args[1], strings.TrimRight(string(password), "\r\n")); err != nil {
			return err
		}
		fmt.Println("Owner credentials updated.")
		return nil
	case "backup":
		if err := store.Backup(ctx, args[1]); err != nil {
			return err
		}
		return os.Chmod(args[1], 0600)
	}

	app, err := nav.NewApp(store, os.DirFS(setting("NAVBARGO_WEB_DIR", "dist/web")), setting("NAVBARGO_PUBLIC_URL", "http://localhost:8080"), os.Getenv("NAVBARGO_LAN_URL"))
	if err != nil {
		return err
	}
	if err := app.StartIcons(ctx); err != nil {
		return err
	}
	defer app.StopIcons()
	server := &http.Server{
		Addr:              setting("NAVBARGO_ADDR", "127.0.0.1:8080"),
		Handler:           app,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       45 * time.Second,
		WriteTimeout:      45 * time.Second,
		IdleTimeout:       time.Minute,
	}
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	log.Printf("NavBarGo listening on %s", server.Addr)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		cancel()
		<-shutdownDone
		return err
	}
	<-shutdownDone
	return nil
}
