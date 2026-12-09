package workerapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/httpclient"
)

// ErrSignedOut means the coordinator refused the machine login: it was
// revoked, never existed, or its user is disabled. Only a new login helps.
var ErrSignedOut = errors.New("this machine is signed out; run dirigent login")

// MachineLoginRequest is a started device-code exchange. DeviceToken is a
// secret that polls and cancels it; never print it.
type MachineLoginRequest struct {
	DeviceToken     string
	Code            string
	ExpiresIn       time.Duration
	Interval        time.Duration
	VerificationURL string
}

// Identity is who a machine login signs in.
type Identity struct {
	EmailAddress  string
	Organizations []Organization
}

// Organization is one the signed-in user administers.
type Organization struct {
	ID   int64
	Name string
	Slug string
}

// MachineLoginStatus is the progress of a login request's exchange.
type MachineLoginStatus = workerv1.MachineLoginExchangeStatus

// MachineLoginComplete carries the login; other statuses mean poll again.
const MachineLoginComplete MachineLoginStatus = "complete"

// StartMachineLogin opens a device-code exchange for a machine called name.
func StartMachineLogin(ctx context.Context, origin, name string) (MachineLoginRequest, error) {
	transport, err := machineLoginTransport(origin, "")
	if err != nil {
		return MachineLoginRequest{}, err
	}
	response, err := transport.StartMachineLoginWithResponse(ctx, workerv1.MachineLoginStartRequest{Name: name, ProtocolVersion: workerv1.CurrentProtocolVersion})
	if err != nil {
		return MachineLoginRequest{}, fmt.Errorf("start machine login: %w", err)
	}
	if response.JSON201 == nil {
		// A request from another protocol revision is refused with a message
		// that says to update.
		return MachineLoginRequest{}, firstAPIError(response.StatusCode(), "machine login", response.JSON400, response.JSON429)
	}
	start := *response.JSON201
	if err := validateComponent("MachineLoginStart", start); err != nil {
		return MachineLoginRequest{}, fmt.Errorf("invalid machine login response: %w", err)
	}
	return MachineLoginRequest{
		DeviceToken: start.DeviceToken, Code: start.Code,
		ExpiresIn: time.Duration(start.ExpiresIn) * time.Second, Interval: time.Duration(start.Interval) * time.Second,
		VerificationURL: origin + string(start.VerificationPath),
	}, nil
}

// ExchangeMachineLogin polls a login request. The login is returned only once,
// with MachineLoginComplete.
func ExchangeMachineLogin(ctx context.Context, origin, deviceToken string) (MachineLoginStatus, string, error) {
	transport, err := machineLoginTransport(origin, deviceToken)
	if err != nil {
		return "", "", err
	}
	response, err := transport.ExchangeMachineLoginWithResponse(ctx)
	if err != nil {
		return "", "", fmt.Errorf("poll machine login: %w", err)
	}
	if response.JSON200 == nil {
		return "", "", firstAPIError(response.StatusCode(), "machine login", response.JSON404, response.JSON429)
	}
	exchange := *response.JSON200
	if err := validateComponent("MachineLoginExchange", exchange); err != nil {
		return "", "", errors.New("invalid machine login response")
	}
	if exchange.Status != MachineLoginComplete {
		return exchange.Status, "", nil
	}
	if exchange.MachineLogin == nil {
		return "", "", errors.New("invalid machine login response")
	}
	return exchange.Status, *exchange.MachineLogin, nil
}

// CancelMachineLogin abandons a login request that was not completed.
func CancelMachineLogin(ctx context.Context, origin, deviceToken string) error {
	transport, err := machineLoginTransport(origin, deviceToken)
	if err != nil {
		return err
	}
	response, err := transport.CancelMachineLoginWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("cancel machine login: %w", err)
	}
	if response.StatusCode() != http.StatusNoContent {
		return firstAPIError(response.StatusCode(), "machine login", response.JSON404, response.JSON429)
	}
	return nil
}

// MachineIdentity asks the coordinator who the login signs in. A refused login
// is ErrSignedOut; another protocol revision is ErrContractIncompatible.
func MachineIdentity(ctx context.Context, origin, login string) (Identity, error) {
	transport, err := machineLoginTransport(origin, login)
	if err != nil {
		return Identity{}, err
	}
	response, err := transport.GetMachineLoginWithResponse(httpclient.WithIdempotentRetry(ctx))
	if err != nil {
		return Identity{}, fmt.Errorf("check machine login: %w", err)
	}
	if response.StatusCode() == http.StatusUnauthorized {
		return Identity{}, ErrSignedOut
	}
	if response.JSON200 == nil {
		return Identity{}, firstAPIError(response.StatusCode(), "machine login", response.JSON429)
	}
	body := *response.JSON200
	if body.ProtocolVersion != workerv1.CurrentProtocolVersion {
		return Identity{}, ErrContractIncompatible
	}
	if err := validateComponent("MachineLoginIdentity", body); err != nil {
		return Identity{}, fmt.Errorf("invalid machine login response: %w", err)
	}
	identity := Identity{EmailAddress: body.User.EmailAddress}
	for _, organization := range body.Organizations {
		identity.Organizations = append(identity.Organizations, Organization{ID: organization.Id, Name: organization.Name, Slug: organization.Slug})
	}
	return identity, nil
}

// RevokeMachineLogin revokes the login on the coordinator. A login the
// coordinator already refuses is ErrSignedOut.
func RevokeMachineLogin(ctx context.Context, origin, login string) error {
	transport, err := machineLoginTransport(origin, login)
	if err != nil {
		return err
	}
	response, err := transport.RevokeMachineLoginWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("revoke machine login: %w", err)
	}
	switch response.StatusCode() {
	case http.StatusNoContent:
		return nil
	case http.StatusUnauthorized:
		return ErrSignedOut
	}
	return firstAPIError(response.StatusCode(), "machine login", response.JSON429)
}

func machineLoginTransport(origin, bearer string) (*workerv1.ClientWithResponses, error) {
	options := []workerv1.ClientOption{workerv1.WithHTTPClient(httpclient.New(30 * time.Second))}
	if bearer != "" {
		options = append(options, workerv1.WithRequestEditorFn(func(_ context.Context, request *http.Request) error {
			request.Header.Set("Authorization", "Bearer "+bearer)
			return nil
		}))
	}
	transport, err := workerv1.NewClientWithResponses(origin, options...)
	if err != nil {
		return nil, fmt.Errorf("configure worker API client: %w", err)
	}
	return transport, nil
}
