package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

// canCountDrops says that droppedPackets works here.
const canCountDrops = true

// droppedPackets returns how many packets the kernel dropped because the UDP socket at
// this port was full.
func droppedPackets(t *testing.T, port int) int64 {
	b, err := os.ReadFile("/proc/net/udp")
	if err != nil {
		t.Error(err)
		return 0
	}
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) > 12 && strings.HasSuffix(f[1], fmt.Sprintf(":%04X", port)) {
			n, _ := strconv.ParseInt(f[len(f)-1], 10, 64)
			return n
		}
	}
	return 0
}
