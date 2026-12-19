//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

func report(msg string)    { fmt.Fprintln(os.Stderr, msg) }
func engine(string) string { bin, _ := exec.LookPath("mpv"); return bin }

var exitRequested = make(chan struct{}, 1)

type desktopInstance struct{}

func startInstance() (*desktopInstance, error) { return &desktopInstance{}, nil }
func (*desktopInstance) close()                {}

func requestExit() {
	select {
	case exitRequested <- struct{}{}:
	default:
	}
}

// Development host only. Never print a cloud URL, cookie, or QR payload.
func (*desktopInstance) display(address, dir string, downloading func() bool) error {
	done := make(chan os.Signal, 1)
	signal.Notify(done, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(done)
	fmt.Println("仅本机访问，勿分享此地址", address)
	select {
	case <-done:
	case <-exitRequested:
	}
	return nil
}
