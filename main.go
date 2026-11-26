//go:build !setupdemo

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"
)

func main() {
	if err := run(os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	const usage = "Usage: forever-xp [discover|install|scan|watch] [-config path]\n" +
		"With no command, watch installs the bundled addon and watches for completed saves."
	command := "watch"
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	switch command {
	case "-h", "--help", "help":
		fmt.Println(usage)
		return nil
	case "discover", "install", "scan", "watch":
	default:
		return errors.New(usage)
	}

	configPath, err := defaultConfigPath()
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.StringVar(&configPath, "config", configPath, "path to a plain-text config file")
	flags.Usage = func() { fmt.Fprintln(flags.Output(), usage); flags.PrintDefaults() }
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New(usage)
	}

	cfg, err := loadConfig(configPath)
	if err != nil {
		return fmt.Errorf("config %s: %w", configPath, err)
	}
	root, err := discoverWoW(cfg.wowPath)
	if err != nil {
		return fmt.Errorf("%w\nConfig: %s", err, configPath)
	}
	fmt.Println("WoW Forever:", root)
	fmt.Println("Config:", configPath)

	if command == "discover" {
		return nil
	}
	if command == "watch" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return watch(ctx, root, cfg.character)
	}
	if command == "install" {
		message, err := installForCurrentSession(root)
		if err == nil {
			fmt.Println(message)
		}
		return err
	}
	saved, err := latestSnapshot(root, cfg.character)
	if err == nil {
		fmt.Println(saved)
	}
	return err
}

func watch(ctx context.Context, root, character string) error {
	fmt.Println("Watching for WoW saves. Press Ctrl+C to stop.")
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()

	var lastSnapshot snapshot
	var lastInstallError, lastScanError string
	installPending := true
	for {
		if installPending {
			message, err := installForCurrentSession(root)
			switch {
			case err == nil:
				fmt.Println(message)
				installPending = false
			case err.Error() != lastInstallError:
				fmt.Println(err)
				lastInstallError = err.Error()
			}
		}
		saved, err := latestSnapshot(root, character)
		switch {
		case err != nil:
			if lastSnapshot.savedAt.IsZero() && err.Error() != lastScanError {
				fmt.Println(err)
				lastScanError = err.Error()
			}
		case saved != lastSnapshot && !saved.savedAt.Before(lastSnapshot.savedAt):
			fmt.Println(saved)
			lastSnapshot = saved
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}
