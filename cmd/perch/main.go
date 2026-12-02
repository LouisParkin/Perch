package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/LouisParkin/Perch/internal/perch"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := perch.Execute(ctx, os.Args[1:], perch.Options{
		Runner: &perch.ClaudeRunner{}, Machine: &perch.OfficialInstaller{}, Forge: &perch.GitHubForge{},
		Terminal: perch.NewConsole(os.Stdin, os.Stdout, os.Getenv("EDITOR")),
		Colibri:  &perch.ColiCLI{},
		Clock:    perch.WallClock{},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "perch:", err)
		os.Exit(1)
	}
}
