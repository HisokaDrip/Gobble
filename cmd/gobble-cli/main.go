// Command gobble-cli is Gobble without the window: handy for scripts and used
// by the Windows CI test that extracts onto a deliberately small virtual disk.
//
//	gobble-cli analyze Game.zip
//	gobble-cli extract Game.zip -o D:\Games\Game
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime/pprof"
	"strings"

	"github.com/HisokaDrip/Gobble/internal/engine"
)

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  gobble-cli analyze <archive> [-o folder] [-p password]
  gobble-cli extract <archive> [-o folder] [-p password] [-normal] [-no-verify] [-stream] [-margin MB] [-delete]`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 3 {
		usage()
	}
	cmd, archive := os.Args[1], os.Args[2]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	out := fs.String("o", "", "output folder (default: next to the archive)")
	pw := fs.String("p", "", "password")
	normal := fs.Bool("normal", false, "don't free the archive while extracting")
	noVerify := fs.Bool("no-verify", false, "skip the check pass")
	stream := fs.Bool("stream", false, "allow freeing inside files bigger than the free space")
	marginMB := fs.Int64("margin", 0, "free space to always leave, in MB (0 = automatic)")
	del := fs.Bool("delete", false, "with -normal: delete the archive when done")
	quiet := fs.Bool("q", false, "no progress output")
	cpuprofile := fs.String("cpuprofile", "", "write a CPU profile to this file (for speed work)")
	fs.Parse(os.Args[3:])
	if *cpuprofile != "" {
		f, err := os.Create(*cpuprofile)
		if err != nil {
			fail(err)
		}
		pprof.StartCPUProfile(f)
		defer pprof.StopCPUProfile()
	}

	info, err := engine.Analyze(archive, *pw, *out)
	if err != nil {
		fail(err)
	}
	if cmd == "analyze" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(info)
		return
	}
	if cmd != "extract" {
		usage()
	}
	p := info.Plan
	fmt.Fprintf(os.Stderr, "%s: %d files, %s -> %s. Free %s. Normal needs %s, Gobble needs %s (%s)\n",
		info.Name, info.Files, size(info.ArchiveBytes), size(info.Total), size(p.Free), size(p.NormalNeed), size(p.GobbleNeed), p.Strategy)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	last := ""
	res, err := engine.Run(ctx, info, engine.Options{
		OutDir: *out, Password: *pw, Verify: !*noVerify, Gobble: !*normal,
		AllowStreaming: *stream, Margin: *marginMB << 20, DeleteArchive: *del,
	}, engine.Hooks{Progress: func(pr engine.Progress) {
		if *quiet {
			return
		}
		pct := 0.0
		if pr.Total > 0 {
			pct = 100 * float64(pr.Done) / float64(pr.Total)
		}
		line := fmt.Sprintf("%-8s %5.1f%%  archive left %-9s free %-9s peak used %s", pr.Phase, pct, size(pr.ArchiveLeft), size(pr.Free), size(pr.PeakUsed))
		if line != last {
			fmt.Fprintln(os.Stderr, line)
			last = line
		}
	}}, nil)
	if err != nil {
		fail(err)
	}
	if res.DiskFullWaits > 0 {
		fmt.Fprintf(os.Stderr, "note: waited %d times for freed space to become usable\n", res.DiskFullWaits)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.Encode(res)
}

func fail(err error) {
	var e *engine.Error
	if errors.As(err, &e) {
		b, _ := json.Marshal(e)
		fmt.Fprintln(os.Stderr, string(b))
	} else {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(1)
}

func size(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp]), "")
}
