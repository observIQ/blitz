//go:build !linux

package main

import "testing"

const canCountDrops = false

func droppedPackets(*testing.T, int) int64 { return 0 }
