package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"github.com/stranger74x/ilmek/internal/agent"
	"github.com/stranger74x/ilmek/internal/broker"
	"github.com/stranger74x/ilmek/internal/config"
)

func cmdBroker(args []string) error {
	fs := flag.NewFlagSet("broker", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	socketFlag := fs.String("socket", "", "")
	engineFlag := fs.String("engine", "", "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return flag.ErrHelp
		}
		return fmt.Errorf("broker: %w (see `ilmek help`)", err)
	}
	if err := noArgs("broker", fs.Args()); err != nil {
		return err
	}

	sockPath := strings.TrimSpace(*socketFlag)
	if sockPath == "" {
		var err error
		sockPath, err = broker.DefaultSocketPath()
		if err != nil {
			return fmt.Errorf("broker: resolving default socket path: %w", err)
		}
	}

	engineBin := strings.TrimSpace(*engineFlag)
	if engineBin == "" {
		root, err := config.LoadRoot()
		if err != nil {
			return fmt.Errorf("broker: loading config: %w", err)
		}
		engineBin = root.OCIEngine
	}

	if _, err := exec.LookPath(engineBin); err != nil {
		return fmt.Errorf("broker: container engine %q not found on PATH (pass --engine or set oci_engine in config.toml): %w", engineBin, err)
	}

	ln, err := broker.Listen(sockPath)
	if err != nil {
		return fmt.Errorf("broker: %w", err)
	}

	srv := &broker.Server{
		EngineBin: engineBin,
	}
	if agent.HasEmbedded() {
		srv.AgentHash = agent.EmbeddedHash
		srv.AgentBinary = agent.EmbeddedBinary
	} else {
		fmt.Fprintf(os.Stderr, "ilmek broker: warning: %v\n", agent.ErrNoEmbeddedAgent)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fmt.Fprintf(os.Stderr, "ilmek broker: listening on %s (engine: %s)\n", sockPath, engineBin)
	if err := srv.Serve(ctx, ln); err != nil {
		return fmt.Errorf("broker: %w", err)
	}
	return nil
}
