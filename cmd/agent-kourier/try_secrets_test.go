package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/secret"
)

// tryToken is the token the tests keep in a secrets directory: a fake constant, which no output may hold.
const tryToken = "CANARY-try-token-not-a-secret"

// writeSecret writes content, with mode, to <dir>/<file> and makes the directories above it.
func writeSecret(t *testing.T, dir, file string, mode os.FileMode, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // WriteFile is subject to the umask
		t.Fatal(err)
	}
}

// The secrets directory is read as Secrets are mounted, <dir>/<namespace>/<name>/<key>, and each file is held to the dry run's rules
// on its token file. A file that breaks them is the engine's ErrSecretFile, a problem of the request; a Secret that is not there is
// what a Secret reader says of one (config.ErrSecretNotFound, secret.ErrKeyNotFound, secret.ErrEmptyValue), which the check reports
// as CredentialsUnreadable. No error holds the directory or what a file holds.
func TestSecretsDirReadsMountedSecrets(t *testing.T) {
	dir := t.TempDir()
	writeSecret(t, dir, "team/bearer/token", 0o600, tryToken)
	writeSecret(t, dir, "team/open/token", 0o644, tryToken)
	writeSecret(t, dir, "team/group/token", 0o640, tryToken)
	writeSecret(t, dir, "team/execute/token", 0o601, tryToken)
	writeSecret(t, dir, "team/readonly/token", 0o400, tryToken)
	writeSecret(t, dir, "team/big/token", 0o600, strings.Repeat("x", maxSecretFile+1))
	writeSecret(t, dir, "team/empty/token", 0o600, "")
	for _, d := range []string{"team/nokey", "team/link", "team/dir/token"} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(d)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "team", "bearer", "token"), filepath.Join(dir, "team", "link", "token")); err != nil {
		t.Fatal(err)
	}
	r := secretsDir{dir: dir}

	for _, name := range []string{"bearer", "readonly"} { // any mode that gives the group and others nothing
		got, err := r.Value(t.Context(), "team", name, "token")
		if err != nil || got.Reveal() != tryToken {
			t.Fatalf("Value of %s = %v, %v; want the file's bytes", name, got, err)
		}
	}
	for _, tc := range []struct {
		name, secretName, key string
		want                  error
		says                  string
	}{
		{"a file others can read", "open", "token", tryout.ErrSecretFile, "secret file <secrets>/team/open/token has mode 0644; it holds a secret, so chmod 600 it"},
		{"a file the group can read", "group", "token", tryout.ErrSecretFile, "has mode 0640"},
		{"a file others can execute", "execute", "token", tryout.ErrSecretFile, "has mode 0601"},
		{"a link", "link", "token", tryout.ErrSecretFile, "secret file <secrets>/team/link/token is a symbolic link; name the file itself"},
		{"a directory", "dir", "token", tryout.ErrSecretFile, "secret file <secrets>/team/dir/token is not a regular file"},
		{"a file past the bound", "big", "token", tryout.ErrSecretFile, "secret file <secrets>/team/big/token is larger than 65536 bytes"},
		{"no directory for the Secret", "missing", "token", config.ErrSecretNotFound, "secret not found: no directory <secrets>/team/missing/"},
		{"no file for the key", "nokey", "token", secret.ErrKeyNotFound, "key not found: no file <secrets>/team/nokey/token"},
		{"an empty file", "empty", "token", secret.ErrEmptyValue, "empty value: the secret file <secrets>/team/empty/token is empty"},
		{"a key that climbs out", "bearer", "../bearer/token", tryout.ErrSecretFile, "is not a name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := r.Value(t.Context(), "team", tc.secretName, tc.key)
			if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("Value = %v; want an error that wraps %q and says %q", err, tc.want, tc.says)
			}
			if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), "CANARY") {
				t.Errorf("error %q names the directory or holds the token", err)
			}
		})
	}
}
