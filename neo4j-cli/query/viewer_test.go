// Copyright (c) "Neo4j"
// Neo4j Sweden AB [http://neo4j.com]

package query

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/neo4j/cli/common/clierr"
)

// withEnvFn installs a fake env lookup that resolves to the supplied map.
// Anything not in the map returns the empty string (mirroring os.Getenv's
// behaviour for unset variables) so tests only declare the variables they
// care about.
func withEnvFn(t *testing.T, env map[string]string) {
	t.Helper()
	orig := envFn
	envFn = func(k string) string { return env[k] }
	t.Cleanup(func() { envFn = orig })
}

// withLookPathFn installs a fake PATH lookup that succeeds only for binaries
// in the supplied set. Used to drive the auto-detection precedence branches
// without depending on what's actually installed on the test machine.
func withLookPathFn(t *testing.T, available map[string]bool) {
	t.Helper()
	orig := lookPathFn
	lookPathFn = func(name string) (string, error) {
		if available[name] {
			return "/usr/bin/" + name, nil
		}
		return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
	}
	t.Cleanup(func() { lookPathFn = orig })
}

// TestResolveViewer_AutoDetect drives every precedence branch in
// resolveViewer. Cases are ordered to match the algorithm's documented
// numbering (env override → identity hints → PATH fallback → not found)
// so a failure points straight at the branch that broke.
func TestResolveViewer_AutoDetect(t *testing.T) {
	tcs := []struct {
		name    string
		env     map[string]string
		onPath  map[string]bool
		want    []string
		wantErr bool
	}{
		{
			name:   "env override wins over everything else",
			env:    map[string]string{envViewerOverride: "chafa -s 80x40"},
			onPath: map[string]bool{"imgcat": true, "chafa": false},
			want:   []string{"chafa", "-s", "80x40"},
		},
		{
			name:   "iTerm.app identity hint -> imgcat when present",
			env:    map[string]string{"TERM_PROGRAM": "iTerm.app"},
			onPath: map[string]bool{"imgcat": true, "chafa": true},
			want:   []string{"imgcat"},
		},
		{
			name:   "LC_TERMINAL=iTerm2 identity hint -> imgcat when present",
			env:    map[string]string{"LC_TERMINAL": "iTerm2"},
			onPath: map[string]bool{"imgcat": true},
			want:   []string{"imgcat"},
		},
		{
			name:   "iTerm identity hint falls through when imgcat missing",
			env:    map[string]string{"TERM_PROGRAM": "iTerm.app"},
			onPath: map[string]bool{"chafa": true},
			want:   []string{"chafa"},
		},
		{
			name:   "WezTerm identity hint -> wezterm imgcat",
			env:    map[string]string{"TERM_PROGRAM": "WezTerm"},
			onPath: map[string]bool{"wezterm": true},
			want:   []string{"wezterm", "imgcat"},
		},
		{
			name:   "xterm-kitty TERM -> kitten icat when kitten present",
			env:    map[string]string{"TERM": "xterm-kitty"},
			onPath: map[string]bool{"kitten": true},
			want:   []string{"kitten", "icat"},
		},
		{
			name:   "xterm-kitty TERM falls back to kitty +kitten icat",
			env:    map[string]string{"TERM": "xterm-kitty"},
			onPath: map[string]bool{"kitty": true},
			want:   []string{"kitty", "+kitten", "icat"},
		},
		{
			name:   "KITTY_WINDOW_ID set with no TERM -> kitten icat",
			env:    map[string]string{"KITTY_WINDOW_ID": "1"},
			onPath: map[string]bool{"kitten": true},
			want:   []string{"kitten", "icat"},
		},
		{
			name:   "Ghostty resources dir -> kitten icat",
			env:    map[string]string{"GHOSTTY_RESOURCES_DIR": "/x"},
			onPath: map[string]bool{"kitten": true},
			want:   []string{"kitten", "icat"},
		},
		{
			name:   "no hints, only chafa on PATH -> chafa",
			env:    map[string]string{},
			onPath: map[string]bool{"chafa": true},
			want:   []string{"chafa"},
		},
		{
			name:   "no hints, only viu on PATH -> viu",
			env:    map[string]string{},
			onPath: map[string]bool{"viu": true},
			want:   []string{"viu"},
		},
		{
			name:   "no hints, only timg on PATH -> timg",
			env:    map[string]string{},
			onPath: map[string]bool{"timg": true},
			want:   []string{"timg"},
		},
		{
			name:    "nothing available anywhere -> usage error",
			env:     map[string]string{},
			onPath:  map[string]bool{},
			wantErr: true,
		},
	}

	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			withEnvFn(t, tc.env)
			withLookPathFn(t, tc.onPath)
			got, err := resolveViewer()
			if tc.wantErr {
				require.Error(t, err)
				var ce *clierr.CLIError
				assert.True(t, errors.As(err, &ce), "expected *clierr.CLIError")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestResolveViewer_EnvOverrideMalformed ensures a shell-quoting error in
// the override env var surfaces as a usage error rather than being silently
// ignored — otherwise users would think their override worked and get
// confused by the auto-detection result.
func TestResolveViewer_EnvOverrideMalformed(t *testing.T) {
	withEnvFn(t, map[string]string{envViewerOverride: `chafa "unterminated`})
	withLookPathFn(t, map[string]bool{"chafa": true})
	_, err := resolveViewer()
	require.Error(t, err)
	var ce *clierr.CLIError
	assert.True(t, errors.As(err, &ce))
}

// TestResolveViewerFromFlags covers the three-state flag handling that sits
// between the cobra surface and the resolveViewer auto-detector.
func TestResolveViewerFromFlags(t *testing.T) {
	mkCmd := func(show bool, showWith string) *cobra.Command {
		c := &cobra.Command{}
		c.Flags().Bool("show", show, "")
		c.Flags().String("show-with", showWith, "")
		return c
	}

	t.Run("neither flag set returns (nil, false, nil)", func(t *testing.T) {
		argv, want, err := resolveViewerFromFlags(mkCmd(false, ""))
		require.NoError(t, err)
		assert.False(t, want)
		assert.Nil(t, argv)
	})

	t.Run("--show-with wins over --show", func(t *testing.T) {
		argv, want, err := resolveViewerFromFlags(mkCmd(true, "chafa -s 80x40"))
		require.NoError(t, err)
		assert.True(t, want)
		assert.Equal(t, []string{"chafa", "-s", "80x40"}, argv)
	})

	t.Run("empty --show-with falls back to --show auto-detect", func(t *testing.T) {
		withEnvFn(t, map[string]string{})
		withLookPathFn(t, map[string]bool{"chafa": true})
		argv, want, err := resolveViewerFromFlags(mkCmd(true, ""))
		require.NoError(t, err)
		assert.True(t, want)
		assert.Equal(t, []string{"chafa"}, argv)
	})

	t.Run("--show-with with unparseable shell quoting is a usage error", func(t *testing.T) {
		_, want, err := resolveViewerFromFlags(mkCmd(false, `"unterminated`))
		assert.True(t, want, "want=true so the caller knows the user opted in")
		require.Error(t, err)
		var ce *clierr.CLIError
		assert.True(t, errors.As(err, &ce))
	})

	t.Run("--show with no viewer surfaces auto-detect error", func(t *testing.T) {
		withEnvFn(t, map[string]string{})
		withLookPathFn(t, map[string]bool{})
		_, want, err := resolveViewerFromFlags(mkCmd(true, ""))
		assert.True(t, want)
		require.Error(t, err)
	})
}
