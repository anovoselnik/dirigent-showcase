package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/credentials"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

type machineLoginStore interface {
	SaveMachineLogin(apiOrigin, login string) error
	LoadMachineLogin(apiOrigin string) (string, error)
	DeleteMachineLogin(apiOrigin string) error
}

var newMachineLoginStore = func() (machineLoginStore, error) {
	return credentials.NewStore()
}

var machineName = os.Hostname

var openBrowser = func(ctx context.Context, address string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	// Only the public verification URL is passed to the browser process.
	return exec.CommandContext(ctx, name, address).Run()
}

// loginCommandFor is the command that signs this machine in to origin.
func loginCommandFor(origin string) string {
	if origin == defaultSetupAPIOrigin {
		return "dirigent login"
	}
	return "dirigent login --api-origin " + origin
}

// signedOutError says this machine has no working login to a coordinator and
// how to get one. It is a workerapi.ErrSignedOut.
type signedOutError struct{ origin string }

func (err signedOutError) Error() string {
	return fmt.Sprintf("This machine is not signed in to %s; run `%s`.", err.origin, loginCommandFor(err.origin))
}

func (signedOutError) Unwrap() error { return workerapi.ErrSignedOut }

// signedInClient authenticates with this machine's login to origin. The login
// is read again after the coordinator refuses it, so a running engine resumes
// once the user signs in again. The returned login is for redaction only.
func signedInClient(origin string) (*workerapi.Client, string, error) {
	store, err := newMachineLoginStore()
	if err != nil {
		return nil, "", err
	}
	login, err := store.LoadMachineLogin(origin)
	if errors.Is(err, credentials.ErrNoMachineLogin) {
		return nil, "", signedOutError{origin}
	}
	if err != nil {
		return nil, "", err
	}
	client, err := workerapi.NewSignedInClient(origin, func() (string, error) { return store.LoadMachineLogin(origin) })
	if err != nil {
		return nil, "", errors.New("invalid Rails connection configuration")
	}
	return client, login, nil
}

// loginCommand signs this machine in to a Rails coordinator once, as the user
// who confirms the code in the browser. The login is stored per coordinator
// origin and is never printed.
func loginCommand(ctx context.Context, args []string, output io.Writer) error {
	origin, err := machineLoginOrigin("login", args)
	if err != nil {
		return err
	}
	store, err := newMachineLoginStore()
	if err != nil {
		return err
	}
	if existing, err := store.LoadMachineLogin(origin); err == nil {
		identity, err := workerapi.MachineIdentity(ctx, origin, existing)
		if err == nil {
			_, err = fmt.Fprintf(output, "Already signed in to %s as %s.\n", origin, identity.EmailAddress)
			return err
		}
		if !errors.Is(err, workerapi.ErrSignedOut) {
			return fmt.Errorf("check the stored machine login: %w", err)
		}
		fmt.Fprintln(output, "The stored machine login no longer works; signing in again.")
	} else if !errors.Is(err, credentials.ErrNoMachineLogin) {
		return err
	}

	login, err := deviceLogin(ctx, origin, currentMachineName(), output)
	if err != nil {
		return err
	}
	// Only a login the coordinator confirms is stored. One that cannot be
	// confirmed or stored is revoked, so no login stays active that this
	// machine cannot use or log out.
	identity, err := workerapi.MachineIdentity(ctx, origin, login)
	if err != nil {
		revokeUnstoredLogin(origin, login)
		return fmt.Errorf("confirm machine login: %w", err)
	}
	if err := store.SaveMachineLogin(origin, login); err != nil {
		revokeUnstoredLogin(origin, login)
		return fmt.Errorf("store machine login: %w", err)
	}
	if _, err := fmt.Fprintf(output, "Signed in to %s as %s. The login is stored outside any repository.\n", origin, identity.EmailAddress); err != nil {
		return err
	}
	names := make([]string, 0, len(identity.Organizations))
	for _, organization := range identity.Organizations {
		names = append(names, organization.Name)
	}
	if len(names) == 0 {
		_, err = fmt.Fprintln(output, "This account administers no workspace yet.")
	} else {
		_, err = fmt.Fprintf(output, "Administers: %s\n", strings.Join(names, ", "))
	}
	return err
}

// logoutCommand revokes the machine login on the coordinator and removes the
// local copy. A login the coordinator already refuses is only removed.
func logoutCommand(ctx context.Context, args []string, output io.Writer) error {
	origin, err := machineLoginOrigin("logout", args)
	if err != nil {
		return err
	}
	store, err := newMachineLoginStore()
	if err != nil {
		return err
	}
	login, err := store.LoadMachineLogin(origin)
	if errors.Is(err, credentials.ErrNoMachineLogin) {
		_, err = fmt.Fprintf(output, "Not signed in to %s.\n", origin)
		return err
	}
	if err != nil {
		return err
	}
	if err := workerapi.RevokeMachineLogin(ctx, origin, login); err != nil && !errors.Is(err, workerapi.ErrSignedOut) {
		return fmt.Errorf("revoke machine login; the local copy is kept so you can retry, or revoke it in the browser under Active sessions: %w", err)
	}
	if err := store.DeleteMachineLogin(origin); err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "Signed out of %s. The machine login is revoked and removed from this machine.\n", origin)
	return err
}

func revokeUnstoredLogin(origin, login string) {
	cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	_ = workerapi.RevokeMachineLogin(cleanup, origin, login)
}

func machineLoginOrigin(command string, args []string) (string, error) {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	apiOrigin := flags.String("api-origin", "", "Rails coordinator origin")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return "", fmt.Errorf("usage: dirigent %s [--api-origin URL]", command)
	}
	origin := strings.TrimRight(*apiOrigin, "/")
	if origin == "" {
		origin = defaultSetupAPIOrigin
	}
	if err := controlroot.ValidateAPIOrigin(origin); err != nil {
		return "", errors.New("--api-origin must be an HTTPS Rails origin (HTTP allowed only on loopback), without credentials, path, query or fragment")
	}
	return origin, nil
}

// deviceLogin runs the device-code exchange: it shows the URL and code, opens
// the browser, and polls until the user confirms, cancels, or the code expires.
// An unfinished request is cancelled on the coordinator.
func deviceLogin(ctx context.Context, origin, name string, output io.Writer) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	request, err := workerapi.StartMachineLogin(ctx, origin, name)
	if err != nil {
		return "", err
	}
	completed := false
	defer func() {
		if !completed {
			cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			_ = workerapi.CancelMachineLogin(cleanup, origin, request.DeviceToken)
		}
	}()
	if _, err := fmt.Fprintf(output, "Sign in this machine (%s) to %s\nOpen %s\nLogin code: %s\nConfirm the code in your browser. Expires in %d seconds; Ctrl-C cancels.\n",
		name, origin, request.VerificationURL, request.Code, int(request.ExpiresIn.Seconds())); err != nil {
		return "", err
	}
	browserCtx, stopBrowser := context.WithTimeout(ctx, 3*time.Second)
	if err := openBrowser(browserCtx, request.VerificationURL); err != nil {
		fmt.Fprintln(output, "Browser launch unavailable. Open the URL above on another device and enter the code.")
	}
	stopBrowser()
	expires, stopExpiry := context.WithTimeout(ctx, request.ExpiresIn)
	defer stopExpiry()
	ticker := time.NewTicker(request.Interval)
	defer ticker.Stop()
	ended := errors.New("login cancelled or expired; run dirigent login again")
	for {
		select {
		case <-expires.Done():
			return "", ended
		case <-ticker.C:
			status, login, err := workerapi.ExchangeMachineLogin(expires, origin, request.DeviceToken)
			if err != nil && expires.Err() != nil {
				// The code expired or the user cancelled while a poll was in flight.
				return "", ended
			}
			if err != nil {
				return "", err
			}
			if status == workerapi.MachineLoginComplete {
				completed = true
				return login, nil
			}
		}
	}
}

// currentMachineName is the host name, bounded and printable, shown to the
// user when confirming and in the browser's list of machine logins.
func currentMachineName() string {
	name, err := machineName()
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(name))
	for len(name) > 100 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	if err != nil || strings.TrimSpace(name) == "" {
		return "unnamed machine"
	}
	return strings.TrimSpace(name)
}
