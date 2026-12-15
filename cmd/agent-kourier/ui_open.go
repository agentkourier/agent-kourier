package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"syscall"
)

// pageAddressShape is the shape of every address pageAddress makes. A redirect is written only for one of this shape, so that nothing
// in the file can be read as markup, whatever the address held.
var pageAddressShape = regexp.MustCompile(`^http://127\.0\.0\.1:[1-9][0-9]{0,4}/#t=[0-9a-f]{64}$`)

// redirectPage is the file the browser is given in place of the page's address, which holds the token and so is never put on a
// command line, where another user of the computer could read it. It sends the browser on to the address, fragment and all, with no
// script: its policy allows none. The link is for a browser that does not follow the refresh.
const redirectPage = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'">
<meta name="referrer" content="no-referrer">
<meta http-equiv="refresh" content="0; url=%[1]s">
<title>agent-kourier ui</title>
</head>
<body><p><a href="%[1]s">Open agent-kourier ui</a></p></body>
</html>
`

// openPage writes a file that sends the browser on to address and hands its path to open. It returns the function that removes the
// file, which the caller calls when the command stops (calling it again does nothing), and the opener's channel. An opener that
// started may have handed the file on, and the browser may read it at any time until then, even after the opener ended with an
// error; an opener that did not start read nothing, and the file is removed at once. The file is made by os.CreateTemp, which gives
// only its owner access to it.
func openPage(ctx context.Context, address string, open opener) (remove func(), exited <-chan error, err error) {
	path, err := writeRedirect(address)
	if err != nil {
		return func() {}, nil, err
	}
	remove = func() { _ = os.Remove(path) }
	if exited, err = open(ctx, path); err != nil {
		remove()
	}
	return remove, exited, err
}

// writeRedirect writes the redirect to address into a new file of the temporary directory, and returns its absolute path.
func writeRedirect(address string) (string, error) {
	if !pageAddressShape.MatchString(address) {
		return "", errors.New("the page's address is not of the shape the command makes")
	}
	f, err := os.CreateTemp("", "agent-kourier-ui-*.html")
	if err != nil {
		return "", fmt.Errorf("write the page's redirect: %w", err)
	}
	path := f.Name()
	_, err = fmt.Fprintf(f, redirectPage, html.EscapeString(address))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("write the page's redirect: %w", err)
	}
	return path, nil
}

// openerCommand is the command that opens a file in the default browser on goos: open on macOS, xdg-open on Linux.
func openerCommand(goos string) (string, error) {
	switch goos {
	case "darwin":
		return "open", nil
	case "linux":
		return "xdg-open", nil
	}
	return "", fmt.Errorf("there is no opener on %s", goos)
}

// systemOpener is the command's opener: the system's opener (openerCommand) on path, which is absolute, so that it cannot be read as
// an option.
func systemOpener(ctx context.Context, path string) (<-chan error, error) {
	name, err := openerCommand(runtime.GOOS)
	if err != nil {
		return nil, err
	}
	return startOpener(ctx, name, path)
}

// startOpener starts name with args and returns at once, with a channel that gives its error when it ends. xdg-open may run as long
// as a browser it started, so nothing waits for it: a goroutine reaps it, so that it is never left a zombie, and the command neither
// waits for it nor ends it when it stops (the context is only for its values). It runs in a session of its own, with no terminal, so
// that the Ctrl-C that stops the command never reaches it or a browser it started. Its standard streams are the null device.
func startOpener(ctx context.Context, name string, args ...string) (<-chan error, error) {
	cmd := exec.CommandContext(context.WithoutCancel(ctx), name, args...) //nolint:gosec // the system's opener, on a file this command wrote
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	exited := make(chan error, 1) // never blocks the reaper, read or not
	go func() {
		err := cmd.Wait()
		if err != nil {
			err = fmt.Errorf("%s: %w", name, err)
		}
		exited <- err
	}()
	return exited, nil
}
