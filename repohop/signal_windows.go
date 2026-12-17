package main

import (
	"context"
	"os"
	"os/signal"
)

// signalContext ends when the user presses Ctrl+C or Ctrl+Break, so that git
// commands in progress end with it instead of being left behind.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt)
}
