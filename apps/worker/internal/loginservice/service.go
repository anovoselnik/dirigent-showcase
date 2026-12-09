// Package loginservice installs one repository engine in the user's login manager.
package loginservice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Manager only executes scoped commands against this repository's service identity.
type Manager struct {
	Platform, Home, ConfigDir, Root, Executable, Path string
	UID                                               int
	Run                                               func(context.Context, string, ...string) ([]byte, error)
}

func (m Manager) identity() string {
	sum := sha256.Sum256([]byte(m.Root))
	return fmt.Sprintf("dev.dirigent.engine-%x", sum[:12])
}
func (m Manager) File() (string, error) {
	switch m.Platform {
	case "linux":
		dir := m.ConfigDir
		if dir == "" {
			dir = filepath.Join(m.Home, ".config")
		}
		return filepath.Join(dir, "systemd/user", m.identity()+".service"), nil
	case "darwin":
		return filepath.Join(m.Home, "Library/LaunchAgents", m.identity()+".plist"), nil
	default:
		return "", errors.New("login services require Linux systemd --user or macOS launchd")
	}
}
func (m Manager) command(ctx context.Context, name string, args ...string) ([]byte, error) {
	run := m.Run
	if run == nil {
		run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).CombinedOutput()
		}
	}
	output, err := run(ctx, name, args...)
	if err != nil {
		return output, fmt.Errorf("%s %s failed: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return output, nil
}
func (m Manager) domain() string { return "gui/" + strconv.Itoa(m.UID) }
func (m Manager) target() string { return m.domain() + "/" + m.identity() }

// Contents contains paths only, never project/provider credentials or shell commands.
func (m Manager) Contents() ([]byte, error) {
	for _, value := range []string{m.Root, m.Executable, m.Home, m.Path, m.ConfigDir} {
		if strings.ContainsAny(value, "\x00\r\n") {
			return nil, errors.New("service paths cannot contain NUL or newlines")
		}
	}
	if !filepath.IsAbs(m.Root) || !filepath.IsAbs(m.Executable) || !filepath.IsAbs(m.Home) || (m.ConfigDir != "" && !filepath.IsAbs(m.ConfigDir)) {
		return nil, errors.New("service paths must be absolute")
	}
	if m.Platform == "linux" {
		quote := func(value string) string {
			return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(value) + `"`
		}
		configDir := m.ConfigDir
		if configDir == "" {
			configDir = filepath.Join(m.Home, ".config")
		}
		// SIGTERM reaches only the engine first, allowing it to stop its subprocesses.
		return []byte(fmt.Sprintf("# Managed by Dirigent: %s\n[Unit]\nDescription=Dirigent repository engine\nStartLimitIntervalSec=60\nStartLimitBurst=3\n[Service]\nType=simple\nWorkingDirectory=%s\nExecStart=%s service run\nEnvironment=%s %s\nRestart=on-failure\nRestartSec=5\nKillMode=mixed\nTimeoutStopSec=infinity\nUMask=0077\n[Install]\nWantedBy=default.target\n", m.identity(), quote(m.Root), quote(strings.ReplaceAll(m.Executable, "$", "$$")), quote("PATH="+m.Path), quote("XDG_CONFIG_HOME="+configDir))), nil
	}
	if m.Platform != "darwin" {
		return nil, errors.New("unsupported login service platform")
	}
	escape := func(value string) string {
		var b bytes.Buffer
		_ = xml.EscapeText(&b, []byte(value))
		return b.String()
	}
	return []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- Managed by Dirigent: %s -->
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>service</string><string>run</string></array>
<key>WorkingDirectory</key><string>%s</string>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>%s</string></dict>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
<key>ThrottleInterval</key><integer>5</integer>
<key>ExitTimeOut</key><integer>0</integer>
<key>StandardOutPath</key><string>%s</string>
<key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`, m.identity(), m.identity(), escape(m.Executable), escape(m.Root), escape(m.Path), escape(filepath.Join(m.Root, ".dirigent/logs/service.log")), escape(filepath.Join(m.Root, ".dirigent/logs/service.log")))), nil
}

func ownedFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || stat.Uid != uint32(os.Getuid()) || stat.Nlink != 1 {
		return errors.New("service file must be a regular, singly linked file owned by this user")
	}
	return nil
}
func (m Manager) Install(ctx context.Context, output io.Writer) error {
	path, err := m.File()
	if err != nil {
		return err
	}
	data, err := m.Contents()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	// Never replace another service or silently change an already loaded definition.
	if err := ownedFile(path); err == nil {
		existing, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(existing, data) {
			return errors.New("service definition differs; remove it before reinstalling")
		}
	} else if !os.IsNotExist(err) {
		return err
	} else {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, writeErr := f.Write(data)
		closeErr := f.Close()
		if err := errors.Join(writeErr, closeErr); err != nil {
			return err
		}
	}
	if m.Platform == "linux" {
		if _, err = m.command(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			return err
		}
		_, err = m.command(ctx, "systemctl", "--user", "enable", "--now", path)
	} else {
		if _, err = m.command(ctx, "launchctl", "enable", m.target()); err != nil {
			return err
		}
		if _, probeErr := m.command(ctx, "launchctl", "print", m.target()); probeErr != nil {
			_, err = m.command(ctx, "launchctl", "bootstrap", m.domain(), path)
		}
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "Login service installed: %s\nRun dirigent service status to inspect startup and dirigent attach to connect.\n", path)
	return err
}
func (m Manager) Status(ctx context.Context, output io.Writer) error {
	path, err := m.File()
	if err != nil {
		return err
	}
	if err := ownedFile(path); os.IsNotExist(err) {
		_, err = fmt.Fprintln(output, "Repository login service is not installed.")
		return err
	} else if err != nil {
		return err
	}
	fmt.Fprintf(output, "Login service: %s\n", path)
	var data []byte
	if m.Platform == "linux" {
		data, err = m.command(ctx, "systemctl", "--user", "show", filepath.Base(path), "--property=LoadState,ActiveState,SubState,Result,ExecMainStatus,UnitFileState")
	} else {
		data, err = m.command(ctx, "launchctl", "print", m.target())
	}
	fmt.Fprintln(output, string(data))
	if m.Platform == "linux" {
		fmt.Fprintf(output, "Startup diagnostics: journalctl --user -u %s\n", filepath.Base(path))
	} else {
		fmt.Fprintf(output, "Startup diagnostics: %s\n", filepath.Join(m.Root, ".dirigent/logs/service.log"))
	}
	return err
}

// Remove requires the caller to stop the repository engine before unloading.
func (m Manager) Remove(ctx context.Context, output io.Writer) error {
	path, err := m.File()
	if err != nil {
		return err
	}
	if err := ownedFile(path); os.IsNotExist(err) {
		_, err = fmt.Fprintln(output, "Repository login service is not installed.")
		return err
	} else if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Contains(data, []byte("Managed by Dirigent: "+m.identity())) {
		return errors.New("refusing to remove an unrecognized service definition")
	}
	if m.Platform == "linux" {
		_, err = m.command(ctx, "systemctl", "--user", "disable", "--now", filepath.Base(path))
	} else {
		if _, err = m.command(ctx, "launchctl", "disable", m.target()); err != nil {
			return err
		}
		if _, probeErr := m.command(ctx, "launchctl", "print", m.target()); probeErr == nil {
			_, err = m.command(ctx, "launchctl", "bootout", m.target())
		}
	}
	if err != nil {
		return err
	}
	if err = os.Remove(path); err != nil {
		return err
	}
	if m.Platform == "linux" {
		if _, err = m.command(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(output, "Repository login service removed; workspaces and recovery state retained.")
	return err
}

// Start restores supervision after an intentional stop or a repaired prerequisite.
// It leaves uninstalled repositories alone and never restarts a running service.
func (m Manager) Start(ctx context.Context) error {
	path, err := m.File()
	if err != nil {
		return err
	}
	if err := ownedFile(path); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	if m.Platform == "linux" {
		_, err = m.command(ctx, "systemctl", "--user", "start", filepath.Base(path))
	} else {
		_, err = m.command(ctx, "launchctl", "kickstart", m.target())
	}
	return err
}
