// Command blitz-lua runs a Lua script as a Blitz plugin. Blitz starts it with the
// script as its argument. The guide is sdk/lua/README.md.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"

	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/lua/luaplugin"
)

const (
	defaultMemory = 1024 // MiB
	// maxMemory is the most MiB whose number of bytes fits into 64 bits.
	maxMemory uint64 = math.MaxUint64 >> 20
)

func main() {
	plugin, err := load(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "blitz-lua:", err)
		os.Exit(1)
	}
	blitzplugin.Serve(plugin)
}

// load reads the arguments and loads the script.
func load(args []string, output io.Writer) (blitzplugin.Plugin, error) {
	none := blitzplugin.Plugin{}
	flags := flag.NewFlagSet("blitz-lua", flag.ContinueOnError)
	flags.SetOutput(output)
	flags.Usage = func() {
		fmt.Fprintln(output, "Usage: blitz-lua [flags] script.lua\n\nRuns a Lua script as a Blitz plugin. Blitz starts it.\n\nFlags:")
		flags.PrintDefaults()
	}
	timeout := flags.Duration("timeout", luaplugin.DefaultTimeout, "how long each function of the script may run")
	memory := flags.Uint("memory", defaultMemory, "how much memory the program may use, in `MiB`, or 0 for no limit")
	if err := flags.Parse(args); err != nil {
		return none, err
	}
	if flags.NArg() != 1 {
		return none, errors.New("it needs the path of one script as its argument")
	}
	if *timeout <= 0 {
		return none, fmt.Errorf("the timeout has to be positive, not %v", *timeout)
	}
	if uint64(*memory) > maxMemory {
		return none, fmt.Errorf("the memory has to be at most %d MiB, not %d", maxMemory, *memory)
	}
	if *memory > 0 {
		limitMemory(uint64(*memory)<<20, func() {
			exit(fmt.Sprintf("the script uses more than %d MiB of memory", *memory))
		})
	}
	path := flags.Arg(0)
	source, err := os.ReadFile(path) // #nosec G304 -- the user names the script
	if err != nil {
		return none, err
	}
	plugin, err := luaplugin.Load(filepath.Base(path), source, luaplugin.Options{
		Timeout: *timeout,
		Stuck: func(function string) {
			exit(fmt.Sprintf("the script does not stop in %s, because a library function such as string.find takes too long", function))
		},
	})
	if err != nil {
		return none, err
	}
	// Serve checks this too, but not when the author runs the script by hand.
	_, err = blitzplugin.NewService(plugin)
	return plugin, err
}

// exit ends a program that cannot go on. Blitz starts the plugin again, unless that
// happens too often.
func exit(reason string) {
	slog.Error("the plugin exits: " + reason)
	os.Exit(1)
}
