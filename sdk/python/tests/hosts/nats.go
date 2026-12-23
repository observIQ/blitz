//go:build ignore

// Command nats is a NATS server for instances of Blitz that work together. It prints
// its address as one line, and ends when standard input does.
//
// Usage: nats token
package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

func main() {
	nats, err := server.NewServer(&server.Options{
		Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true, Authorization: os.Args[1],
	})
	if err != nil {
		log.Fatal(err)
	}
	nats.Start()
	if !nats.ReadyForConnections(20 * time.Second) {
		log.Fatal("the server does not start")
	}
	fmt.Println(nats.ClientURL())
	_, _ = io.Copy(io.Discard, os.Stdin)
	nats.Shutdown()
	nats.WaitForShutdown()
}
