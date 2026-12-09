package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"strings"
	"testing"

	"github.com/trustos/hopssh/internal/release"
)

// The flags of make release are checked before anything is tagged: a value
// that is not one of its kinds never reaches release.Run.
func TestParseFlags(t *testing.T) {
	defaults := release.Config{
		Repo:         "trustos/hopssh",
		Bump:         "patch",
		Deploy:       true,
		NomadRepo:    "trustos/oci_nomad_cluster",
		ControlPlane: "https://hopssh.com",
	}
	with := func(change func(c *release.Config)) release.Config {
		c := defaults
		change(&c)
		return c
	}
	cases := []struct {
		name    string
		args    []string
		want    release.Config
		wantErr string // what the error says; "" when the flags are accepted
	}{
		{name: "no flags keep the defaults", want: defaults},
		{
			name: "-deploy=no is passed through",
			args: []string{"-deploy=no"},
			want: with(func(c *release.Config) { c.Deploy = false }),
		},
		{
			name: "-bump=minor is passed through",
			args: []string{"-bump=minor"},
			want: with(func(c *release.Config) { c.Bump = "minor" }),
		},
		{
			name: "-repo and -control-plane are passed through",
			args: []string{"-repo=example/fork", "-control-plane=https://cp.example.invalid"},
			want: with(func(c *release.Config) {
				c.Repo = "example/fork"
				c.ControlPlane = "https://cp.example.invalid"
			}),
		},
		{name: "-deploy=maybe is refused", args: []string{"-deploy=maybe"}, wantErr: `-deploy is yes or no, not "maybe"`},
		{name: "a bad -bump is refused", args: []string{"-bump=tiny"}, wantErr: `-bump: bump must be patch, minor or major, not "tiny"`},
		{name: "an unknown flag is refused", args: []string{"-nope"}, wantErr: "flag provided but not defined"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseFlags(c.args, io.Discard)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("parseFlags(%q) = %v, want an error that says %q", c.args, err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseFlags(%q): %v", c.args, err)
			}
			if got != c.want {
				t.Errorf("parseFlags(%q) = %+v, want %+v", c.args, got, c.want)
			}
		})
	}
}

// -h prints the flags and is not a failure.
func TestParseFlagsHelpPrintsTheFlags(t *testing.T) {
	var out bytes.Buffer
	_, err := parseFlags([]string{"-h"}, &out)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("parseFlags(-h) = %v, want flag.ErrHelp", err)
	}
	if !strings.Contains(out.String(), "-deploy") {
		t.Errorf("help does not list the flags:\n%s", out.String())
	}
}
