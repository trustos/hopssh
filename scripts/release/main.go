// Command release makes a release from the owner's machine: it tags the commit
// of origin/main that CI passed, watches the release runs, approves the signing
// of its own runs and checks what they published (internal/release). make
// release runs it.
//
//	go run ./scripts/release -bump=patch -deploy=yes
package main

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

	"github.com/trustos/hopssh/internal/release"
)

func main() {
	cfg, err := parseFlags(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fail(err)
	}
	dir, err := os.Getwd()
	if err != nil {
		fail(err)
	}
	token, err := githubToken()
	if err != nil {
		fail(err)
	}
	cfg.Dir = dir
	cfg.Token = token
	cfg.Out = os.Stdout
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := release.Run(ctx, cfg); err != nil {
		fail(err)
	}
}

// parseFlags reads the flags of make release and returns the config they ask
// for: the repository, the bump, deploy and the production job and control
// plane. The checkout, the token and the progress output are left to main. A
// value that is not one of its kinds is refused here, before anything is
// tagged. On -h it prints the flags to out and returns flag.ErrHelp.
func parseFlags(args []string, out io.Writer) (release.Config, error) {
	fs := flag.NewFlagSet("release", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	repo := fs.String("repo", "trustos/hopssh", "the GitHub repository, owner/name")
	bump := fs.String("bump", "patch", "the part of the version to raise: patch, minor or major")
	deploy := fs.String("deploy", "yes", "yes or no: run the deploy step after the release")
	nomadRepo := fs.String("nomad-repo", "trustos/oci_nomad_cluster", "the repository of the production job, owner/name")
	controlPlane := fs.String("control-plane", "https://hopssh.com", "the control plane that runs the release")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(out)
			fs.PrintDefaults()
		}
		return release.Config{}, err
	}
	if *deploy != "yes" && *deploy != "no" {
		return release.Config{}, fmt.Errorf("-deploy is yes or no, not %q", *deploy)
	}
	if err := release.ValidBump(*bump); err != nil {
		return release.Config{}, fmt.Errorf("-bump: %w", err)
	}
	return release.Config{
		Repo:         *repo,
		Bump:         *bump,
		Deploy:       *deploy == "yes",
		NomadRepo:    *nomadRepo,
		ControlPlane: *controlPlane,
	}, nil
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "release: %v\n", err)
	os.Exit(1)
}

// githubToken is GH_TOKEN, or else the token of the gh login.
func githubToken() (string, error) {
	if t := strings.TrimSpace(os.Getenv("GH_TOKEN")); t != "" {
		return t, nil
	}
	out, err := exec.Command("gh", "auth", "token").Output()
	if t := strings.TrimSpace(string(out)); err == nil && t != "" {
		return t, nil
	}
	return "", errors.New("no GitHub token: set GH_TOKEN or log in with gh auth login")
}
