package loginservice

import (
	"context"
	"encoding/xml"
	"errors"
	"github.com/anovoselnik/dirigent/apps/worker/internal/credentials"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestServiceLifecycleIsScopedAndRepeatable(t *testing.T) {
	for _, platform := range []string{"linux", "darwin"} {
		t.Run(platform, func(t *testing.T) {
			home := t.TempDir()
			root := filepath.Join(home, "repository")
			var commands []string
			loaded := false
			m := Manager{Platform: platform, Home: home, Root: root, Executable: "/opt/dirigent", Path: "/usr/bin:/bin", UID: 42}
			m.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
				command := name + " " + strings.Join(args, " ")
				commands = append(commands, command)
				if name == "launchctl" && args[0] == "print" && !loaded {
					return nil, errors.New("not loaded")
				}
				if name == "launchctl" && args[0] == "bootstrap" {
					loaded = true
				}
				if name == "launchctl" && args[0] == "bootout" {
					loaded = false
				}
				return []byte("loaded"), nil
			}
			if err := m.Status(context.Background(), io.Discard); err != nil {
				t.Fatal(err)
			}
			if len(commands) != 0 {
				t.Fatal("uninstalled status contacted manager")
			}
			for i := 0; i < 2; i++ {
				if err := m.Install(context.Background(), io.Discard); err != nil {
					t.Fatal(err)
				}
			}
			path, _ := m.File()
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("service permissions: %v %v", info, err)
			}
			if err := m.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := m.Status(context.Background(), io.Discard); err != nil {
				t.Fatal(err)
			}
			evidence := filepath.Join(home, "workspace")
			os.WriteFile(evidence, []byte("uncommitted"), 0600)
			if err := m.Remove(context.Background(), io.Discard); err != nil {
				t.Fatal(err)
			}
			count := len(commands)
			if err := m.Remove(context.Background(), io.Discard); err != nil {
				t.Fatal(err)
			}
			if len(commands) != count {
				t.Fatal("repeat removal contacted manager")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("service file retained")
			}
			if data, err := os.ReadFile(evidence); err != nil || string(data) != "uncommitted" {
				t.Fatal("removed execution evidence")
			}
			for _, command := range commands {
				if strings.Contains(command, "systemctl") && !strings.Contains(command, "--user") {
					t.Fatalf("system manager: %s", command)
				}
				if strings.Contains(command, "launchctl") && !strings.Contains(command, "gui/42") {
					t.Fatalf("system domain: %s", command)
				}
			}
			if platform == "darwin" {
				count := 0
				for _, command := range commands {
					if strings.Contains(command, " bootstrap ") {
						count++
					}
				}
				if count != 1 {
					t.Fatalf("duplicate registration: %v", commands)
				}
			}
		})
	}
}

func TestServiceTemplatesEscapePathsAndExcludeCredentials(t *testing.T) {
	for _, platform := range []string{"linux", "darwin"} {
		t.Run(platform, func(t *testing.T) {
			t.Setenv("DIRIGENT_GITHUB_TOKEN", "do-not-serialize")
			m := Manager{Platform: platform, Home: "/home/example", Root: `/home/example/repo %n $HOME " & < >`, Executable: `/opt/a b/dirigent`, Path: "/opt/tools:/usr/bin"}
			data, err := m.Contents()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "do-not-serialize") {
				t.Fatal("credential persisted")
			}
			if platform == "linux" {
				for _, want := range []string{`%%n $HOME \"`, `ExecStart="/opt/a b/dirigent" service run`, `Restart=on-failure`, `TimeoutStopSec=infinity`, `KillMode=mixed`, `"XDG_CONFIG_HOME=/home/example/.config"`} {
					if !strings.Contains(string(data), want) {
						t.Fatalf("missing %s: %s", want, data)
					}
				}
			} else {
				decoder := xml.NewDecoder(strings.NewReader(string(data)))
				for {
					_, err := decoder.Token()
					if err == io.EOF {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				if !strings.Contains(string(data), "&amp;") || !strings.Contains(string(data), "&lt;") {
					t.Fatal("unescaped plist")
				}
			}
			m.Root += "\nExecStart=/bad"
			if _, err := m.Contents(); err == nil {
				t.Fatal("accepted line injection")
			}
		})
	}
}

func TestInstallAndRemovePreserveConflictsAndManagerFailures(t *testing.T) {
	for _, damage := range []string{"foreign", "symlink", "manager"} {
		t.Run(damage, func(t *testing.T) {
			home := t.TempDir()
			m := Manager{Platform: "linux", Home: home, Root: filepath.Join(home, "repo"), Executable: "/bin/dirigent", Path: "/usr/bin", Run: func(context.Context, string, ...string) ([]byte, error) {
				return nil, errors.New("manager unavailable")
			}}
			path, _ := m.File()
			os.MkdirAll(filepath.Dir(path), 0700)
			foreign := filepath.Join(home, "unrelated")
			os.WriteFile(foreign, []byte("untouched"), 0600)
			switch damage {
			case "foreign":
				os.WriteFile(path, []byte("another service"), 0600)
			case "symlink":
				os.Symlink(foreign, path)
			}
			if err := m.Install(context.Background(), io.Discard); err == nil {
				t.Fatal("installation should fail")
			}
			if err := m.Remove(context.Background(), io.Discard); err == nil {
				t.Fatal("removal should fail")
			}
			if _, err := os.Lstat(path); err != nil {
				t.Fatal("deleted evidence on failure")
			}
			if data, _ := os.ReadFile(foreign); string(data) != "untouched" {
				t.Fatal("foreign file changed")
			}
		})
	}
}

func TestLinuxServiceBindsCustomCredentialDirectory(t *testing.T) {
	m := Manager{Platform: "linux", Home: "/home/test", Root: "/home/test/repo", Executable: "/bin/dirigent", ConfigDir: "/home/test/custom config", Path: "/usr/bin"}
	data, err := m.Contents()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"XDG_CONFIG_HOME=/home/test/custom config"`) {
		t.Fatalf("lost fallback credential directory: %s", data)
	}
	path, err := m.File()
	if err != nil || !strings.HasPrefix(path, m.ConfigDir+"/") {
		t.Fatalf("wrong registration directory: %s %v", path, err)
	}
}

func TestGeneratedLinuxEnvironmentFindsStoredMachineLogin(t *testing.T) {
	home := t.TempDir()
	m := Manager{Platform: "linux", Home: home, Root: filepath.Join(home, "repo"), Executable: "/bin/dirigent", ConfigDir: filepath.Join(home, "custom config"), Path: "/usr/bin"}
	t.Setenv("XDG_CONFIG_HOME", m.ConfigDir)
	// No OS keyring: the login is stored in the protected file fallback.
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(home, "no-keyring"))
	store, err := credentials.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	// Where an OS keyring answers anyway (macOS), leave no fixture in it.
	t.Cleanup(func() { _ = store.DeleteMachineLogin("https://example.com") })
	if err := store.SaveMachineLogin("https://example.com", "fixture-login"); err != nil {
		t.Fatal(err)
	}
	data, err := m.Contents()
	if err != nil {
		t.Fatal(err)
	}
	binding := regexp.MustCompile(`"XDG_CONFIG_HOME=([^"\\]+)"`).FindSubmatch(data)
	if len(binding) != 2 {
		t.Fatalf("missing service environment: %s", data)
	}
	t.Setenv("XDG_CONFIG_HOME", string(binding[1]))
	store, err = credentials.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if value, err := store.LoadMachineLogin("https://example.com"); err != nil || value != "fixture-login" {
		t.Fatalf("login credential lookup: %q %v", value, err)
	}
}
