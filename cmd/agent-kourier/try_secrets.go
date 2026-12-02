package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/secret"
)

// secretsShown is how the output names the --secrets directory, so that no home path reaches it.
const secretsShown = "<secrets>"

// secretsDir is the identity.SecretReader of try --secrets: Secrets laid out as Kubernetes mounts them, one directory for each Secret
// and one file for each key, <dir>/<namespace>/<name>/<key>. A file is held to the dry run's rules on its token file (readSecretFile):
// one that breaks them is an error that wraps tryout.ErrSecretFile, which try reports as a problem of the command (exit 2) before the
// agent is asked anything. A Secret that is not there is an error that wraps what a Secret reader says of it, as the broker's reader
// does: config.ErrSecretNotFound for no directory, secret.ErrKeyNotFound for no file in it, and secret.ErrEmptyValue for an empty file.
// No error holds dir, which it names <secrets>, or anything a file holds.
type secretsDir struct{ dir string }

// Value implements identity.SecretReader.
func (s secretsDir) Value(_ context.Context, namespace, name, key string) (secret.Value, error) {
	// No message has a space or a colon right after a Secret's name, nor "secret:" before a word: the broker redacts what follows
	// "bearer" and a space or a colon (a Secret's name may end in "bearer"), and what follows "secret:", as a credential.
	dirShown := secretsShown + "/" + namespace + "/" + name + "/"
	shown := dirShown + key
	for _, part := range []string{namespace, name, key} {
		// The config's names and keys are checked at load, so this holds; it is checked again because the path is built from them.
		if !filepath.IsLocal(part) || filepath.Base(part) != part {
			return secret.Value{}, secretFileError{fmt.Errorf("secret file %s: %q is not a name", shown, part)}
		}
	}
	secretDir := filepath.Join(s.dir, namespace, name)
	if fi, err := os.Stat(secretDir); errors.Is(err, fs.ErrNotExist) || err == nil && !fi.IsDir() {
		return secret.Value{}, fmt.Errorf("%w: no directory %s", config.ErrSecretNotFound, dirShown)
	} else if err != nil {
		return secret.Value{}, fmt.Errorf("the directory %s for the Secret: %w", dirShown, pathless(err))
	}
	data, err := readSecretFile(filepath.Join(secretDir, key), "secret file "+shown)
	var rule *fileRuleError
	switch {
	case errors.As(err, &rule):
		return secret.Value{}, secretFileError{err}
	case errors.Is(err, fs.ErrNotExist):
		return secret.Value{}, fmt.Errorf("%w: no file %s", secret.ErrKeyNotFound, shown)
	case err != nil:
		return secret.Value{}, fmt.Errorf("secret file %s: %w", shown, pathless(err))
	case len(data) == 0:
		return secret.Value{}, fmt.Errorf("%w: the secret file %s is empty", secret.ErrEmptyValue, shown)
	}
	return secret.New(string(data)), nil
}

// secretFileError is a file under --secrets that breaks the rules a file of a secret is held to: tryout.ErrSecretFile, with the
// text of the rule it broke.
type secretFileError struct{ err error }

func (e secretFileError) Error() string   { return e.err.Error() }
func (e secretFileError) Unwrap() []error { return []error{e.err, tryout.ErrSecretFile} }

// pathless is err without the path an *fs.PathError names, which may be under a home directory.
func pathless(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
