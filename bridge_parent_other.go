//go:build !windows

package main

import (
	"context"
	"os"
	"time"
)

func watchBridgeParent(cancel context.CancelFunc) {
	parent := os.Getppid()
	for os.Getppid() == parent {
		time.Sleep(time.Second)
	}
	cancel()
}
