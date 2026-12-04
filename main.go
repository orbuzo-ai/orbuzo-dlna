// Command source-type is the DLNA source plugin for Orbuzo Desktop.
//
// Orbuzo starts this program once for each DLNA source the user set up, and talks to it with
// JSON-RPC 2.0 over stdin and stdout, one message per line (the Orbuzo source protocol, version
// 1.0). The plugin finds UPnP/DLNA media servers on the local network, lets Orbuzo browse and
// search them, and on request downloads a recording and sends its bytes to the one-time address on
// 127.0.0.1 that Orbuzo gives it.
//
// It is a UPnP control point only: it never opens a listening socket, never reads or writes the
// user's files, and logs to stderr only.
//
// See README.md for what it does and docs/architecture.md for how it is built.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"

	"github.com/orbuzo-ai/orbuzo-dlna/internal/jsonrpc"
	"github.com/orbuzo-ai/orbuzo-dlna/internal/plugin"
)

// version is the plugin's own version, reported to Orbuzo as versions.source_type. Release builds
// set it from the git tag: go build -ldflags "-X main.version=1.2.0".
var version = "0.0.0-dev"

func main() {
	// stdout belongs to the protocol. Everything else, the standard logger included, goes to
	// stderr, which Orbuzo keeps in a log file on the user's computer.
	log.SetOutput(os.Stderr)
	log.SetFlags(0)
	log.SetPrefix("dlna: ")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	p := plugin.New(version)
	conn := jsonrpc.NewConn(os.Stdin, os.Stdout, p.Handle)
	p.SetNotifier(conn)

	// Serve returns when Orbuzo closes stdin: after `shutdown`, or because Orbuzo is gone. Either
	// way it is time to exit, with code 0 for a clean stop.
	if err := conn.Serve(ctx); err != nil {
		log.Printf("stopped reading from Orbuzo: %v", err)
		os.Exit(1)
	}
}
