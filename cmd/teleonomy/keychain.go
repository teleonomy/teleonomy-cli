package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// credStore keeps one login token per API address.
type credStore interface {
	// get returns "" when there is no token.
	get(api string) (token, where string, err error)
	set(api, token string) (where string, err error)
	delete(api string) error
}

const keychainService = "teleonomy-cli"

// osStore uses the OS keychain where the CLI can reach one, and the file
// otherwise.
type osStore struct {
	tool string // "security" on macOS, "secret-tool" on Linux, or ""
	file fileStore
	errw io.Writer
}

func defaultCredStore(dir string, errw io.Writer) credStore {
	s := &osStore{file: fileStore{path: filepath.Join(dir, "credentials.json")}, errw: errw}
	switch runtime.GOOS {
	case "darwin":
		if _, err := exec.LookPath("security"); err == nil {
			s.tool = "security"
		}
	case "linux":
		if _, err := exec.LookPath("secret-tool"); err == nil && os.Getenv("DBUS_SESSION_BUS_ADDRESS") != "" {
			s.tool = "secret-tool"
		}
	}
	return s
}

func (s *osStore) name() string {
	if s.tool == "security" {
		return "the macOS Keychain"
	}
	return "the Secret Service keyring"
}

func (s *osStore) get(api string) (string, string, error) {
	if s.tool != "" {
		var cmd *exec.Cmd
		if s.tool == "security" {
			cmd = exec.Command("security", "find-generic-password", "-s", keychainService, "-a", api, "-w") //nolint:gosec // G204: no shell runs these arguments
		} else {
			cmd = exec.Command("secret-tool", "lookup", "service", keychainService, "account", api) //nolint:gosec // G204: no shell runs these arguments
		}
		if out, err := cmd.Output(); err == nil && len(strings.TrimSpace(string(out))) > 0 {
			return strings.TrimSpace(string(out)), s.name(), nil
		}
	}
	return s.file.get(api)
}

func (s *osStore) set(api, token string) (string, error) {
	// The token comes from the server: in security -i input, neither value may
	// end the quoted argument or the line, or it could run other commands.
	if s.tool == "security" && strings.ContainsAny(api+token, "\"\\ \n\r") {
		fmt.Fprintf(s.errw, "Could not use %s: the API address or the token has a quote, backslash, space or line break.\n", s.name())
	} else if s.tool != "" {
		var cmd *exec.Cmd
		if s.tool == "security" {
			// Interactive mode reads the command from stdin, so the token is
			// never in an argument list that other processes can see.
			cmd = exec.Command("security", "-i")
			cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -s %s -a \"%s\" -w \"%s\"\n", keychainService, api, token))
		} else {
			cmd = exec.Command("secret-tool", "store", "--label", "Teleonomy CLI", "service", keychainService, "account", api) //nolint:gosec // G204: no shell runs these arguments
			cmd.Stdin = strings.NewReader(token)
		}
		if err := cmd.Run(); err == nil {
			if got, _, _ := s.get(api); got == token {
				return s.name(), nil
			}
		}
		fmt.Fprintf(s.errw, "Could not use %s; using a file instead.\n", s.name())
	}
	fmt.Fprintf(s.errw, "Warning: the token is stored in %s, which any program running as you can read.\n", s.file.path)
	return s.file.set(api, token)
}

func (s *osStore) delete(api string) error {
	switch s.tool {
	case "security":
		// Nothing stored is not an error: the file is cleared below either way.
		_ = exec.Command("security", "delete-generic-password", "-s", keychainService, "-a", api).Run() //nolint:gosec // G204: no shell runs these arguments
	case "secret-tool":
		_ = exec.Command("secret-tool", "clear", "service", keychainService, "account", api).Run() //nolint:gosec // G204: no shell runs these arguments
	}
	return s.file.delete(api)
}

// fileStore is credentials.json, mode 0600, in the settings folder.
type fileStore struct{ path string }

func (f fileStore) read() (map[string]string, error) {
	m := map[string]string{}
	b, err := os.ReadFile(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	return m, json.Unmarshal(b, &m)
}

func (f fileStore) write(m map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return os.WriteFile(f.path, b, 0o600)
}

func (f fileStore) get(api string) (string, string, error) {
	m, err := f.read()
	if err != nil || m[api] == "" {
		return "", "", err
	}
	return m[api], f.path, nil
}

func (f fileStore) set(api, token string) (string, error) {
	m, err := f.read()
	if err != nil {
		return "", err
	}
	m[api] = token
	return f.path, f.write(m)
}

func (f fileStore) delete(api string) error {
	m, err := f.read()
	if err != nil || m[api] == "" {
		return err
	}
	delete(m, api)
	return f.write(m)
}
