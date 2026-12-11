package cli_test

import (
	"context"
	"strings"
	"testing"

	"newton/internal/iface/cli"
)

func TestQACommandsAreRegistered(t *testing.T) {
	for _, args := range [][]string{
		{"qa", "--help"},
		{"qa", "run", "--help"},
		{"qa", "show", "--help"},
		{"qa", "history", "--help"},
		{"refine", "--help"},
		{"production", "validate", "--help"},
	} {
		var stdout, stderr strings.Builder
		code := cli.Execute(context.Background(), args, &stdout, &stderr, testBuild)
		if code != cli.ExitOK {
			t.Fatalf("%v exit = %d, stderr = %s", args, code, stderr.String())
		}
		if strings.TrimSpace(stdout.String()) == "" {
			t.Fatalf("%v printed no help", args)
		}
	}
}
