//go:build linux && cgo

package main

/*
#include <signal.h>
#include <stddef.h>

static void resetSIGUSR1Default(void) {
	struct sigaction sa;
	sa.sa_handler = SIG_DFL;
	sigemptyset(&sa.sa_mask);
	sa.sa_flags = 0;
	sigaction(SIGUSR1, &sa, NULL);
}
*/
import "C"

import (
	"os/signal"
	"syscall"
)

// releaseSIGUSR1ForWebKit releases Go's runtime SIGUSR1 handler and resets
// the OS disposition to SIG_DFL so WebKitGTK/JavaScriptCore can claim SIGUSR1
// (signal 10) for GC without emitting an override warning.
func releaseSIGUSR1ForWebKit() {
	signal.Ignore(syscall.SIGUSR1)
	C.resetSIGUSR1Default()
}
