// Command cp-worker is the per-instance Go worker spawned by the Bot Manager.
//
// It is the drop-in replacement for apps/control_plane/connector_worker.py: the
// same CLI flags (--instance, --port), the same environment fallbacks
// (BOT_INSTANCE_ID, BOT_ROOT, BOT_PORT), the same HTTP contract, and the same
// platform connector children.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/instancecfg"
	"botcontrolplane/internal/worker"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	flags := flag.NewFlagSet("cp-worker", flag.ContinueOnError)
	instanceFlag := flags.String(
		"instance",
		os.Getenv("BOT_INSTANCE_ID"),
		"ID của instance bot (mặc định lấy từ BOT_INSTANCE_ID)",
	)
	portFlag := flags.Int(
		"port",
		0,
		"Cổng HTTP nội bộ của worker (mặc định lấy từ BOT_PORT hoặc bot.json)",
	)
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unrecognized arguments: %s\n", strings.Join(flags.Args(), " "))
		return 2
	}

	instanceID := strings.TrimSpace(*instanceFlag)
	if instanceID == "" {
		fmt.Fprintln(os.Stderr, "BOT_INSTANCE_ID là bắt buộc")
		return 2
	}

	// BOT_ROOT wins, then the cwd walk-up that finds apps/frontend/index.html.
	botRoot := config.FindRoot()
	cfg, err := instancecfg.Load(instanceID, botRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Không nạp được cấu hình instance: %v\n", err)
		return 2
	}

	// --port wins; otherwise bot.json (already overridden by BOT_PORT).
	port := *portFlag
	if port == 0 {
		port = cfg.WorkerPort()
	}

	// Keep the WhatsApp session scoped to this instance even when the worker is
	// launched manually (for example from a debugger).
	if _, present := os.LookupEnv("BOT_INSTANCE_ID"); !present {
		_ = os.Setenv("BOT_INSTANCE_ID", cfg.InstanceID)
	}

	return worker.New(cfg, port).Run()
}
