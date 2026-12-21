// Command stub runs the test/a2a fake A2A server. It exists only so the TCK,
// a2a-cli and the golden-task harness can be exercised end to end before the
// real a2a-server backend lands. Do not deploy it.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/stickland1101/bridge/test/a2a/stubserver"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "listen address")
	baseDir := flag.String("base-dir", "", "directory that golden-task workspaces must live under (default: OS temp dir)")
	name := flag.String("name", "bridge-golden-stub", "agent card name")
	flag.Parse()

	srv, err := stubserver.Start(stubserver.Config{Addr: *addr, BaseDir: *baseDir, Name: *name})
	if err != nil {
		log.Fatalf("start stub: %v", err)
	}
	fmt.Printf("stub a2a server listening: url=%s card=%s\n", srv.URL, srv.CardURL)

	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	<-ch
	_ = srv.Close()
}
