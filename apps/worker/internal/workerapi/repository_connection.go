package workerapi

import (
	"context"
	"errors"
	"fmt"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
)

// ConnectedProject is the project setup connects a repository to.
type ConnectedProject struct {
	ID              int64
	Name            string
	Created         bool
	Organization    Organization
	Repository      string
	DevelopmentMode string
}

// ConnectionChoice is one candidate when several projects or organizations
// could take the repository: an existing project when ProjectID is set,
// otherwise an organization that would own a new project.
type ConnectionChoice struct {
	Organization Organization
	ProjectID    int64
	ProjectName  string
}

// RepositoryConnection is either the connected project or the choices the
// user must pick from before asking again.
type RepositoryConnection struct {
	Project *ConnectedProject
	Choices []ConnectionChoice
}

// ConnectRepository asks the coordinator for the project bound to repository
// among the organizations the machine login's user administers, creating one
// when none exists. projectID and organization select among earlier choices.
// A refused login is ErrSignedOut; a missing GitHub App installation or
// connection is an *APIError carrying the coordinator's message and link.
func ConnectRepository(ctx context.Context, origin, login, repository string, projectID int64, organization string) (RepositoryConnection, error) {
	transport, err := machineLoginTransport(origin, login)
	if err != nil {
		return RepositoryConnection{}, err
	}
	request := workerv1.RepositoryConnectionRequest{ProtocolVersion: workerv1.CurrentProtocolVersion, Repository: repository}
	if projectID != 0 {
		// A non-positive choice fails validation instead of being dropped.
		request.ProjectId = &projectID
	}
	if organization != "" {
		request.Organization = &organization
	}
	if err := validateComponent("RepositoryConnectionRequest", request); err != nil {
		return RepositoryConnection{}, fmt.Errorf("invalid repository connection request: %w", err)
	}
	response, err := transport.ConnectRepositoryWithResponse(ctx, request)
	if err != nil {
		return RepositoryConnection{}, fmt.Errorf("connect repository: %w", err)
	}
	if response.JSON200 == nil {
		err := firstAPIError(response.StatusCode(), "repository connection", response.JSON400, response.JSON401, response.JSON403, response.JSON404, response.JSON409, response.JSON422, response.JSON429, response.JSON503)
		var api *APIError
		if response.StatusCode() == 400 && errors.As(err, &api) && api.Code == workerv1.InvalidRequest {
			// The coordinator refuses another protocol revision this way.
			return RepositoryConnection{}, errors.Join(ErrContractIncompatible, err)
		}
		return RepositoryConnection{}, err
	}
	body := *response.JSON200
	if body.ProtocolVersion != workerv1.CurrentProtocolVersion {
		return RepositoryConnection{}, ErrContractIncompatible
	}
	if err := validateComponent("RepositoryConnection", body); err != nil {
		return RepositoryConnection{}, fmt.Errorf("invalid repository connection response: %w", err)
	}
	switch body.Status {
	case workerv1.RepositoryConnected:
		if body.Project == nil || body.Project.Repository != repository || projectID > 0 && body.Project.Id != projectID {
			return RepositoryConnection{}, errors.New("invalid repository connection response: project does not match the repository")
		}
		project := body.Project
		return RepositoryConnection{Project: &ConnectedProject{
			ID: project.Id, Name: project.Name, Created: project.Created, Repository: project.Repository,
			DevelopmentMode: string(project.DevelopmentMode),
			Organization:    Organization{ID: project.Organization.Id, Name: project.Organization.Name, Slug: project.Organization.Slug},
		}}, nil
	case workerv1.RepositoryChoiceRequired:
		if body.Choices == nil || len(*body.Choices) < 2 {
			return RepositoryConnection{}, errors.New("invalid repository connection response: choices missing")
		}
		var connection RepositoryConnection
		for _, choice := range *body.Choices {
			entry := ConnectionChoice{Organization: Organization{ID: choice.Organization.Id, Name: choice.Organization.Name, Slug: choice.Organization.Slug}}
			if choice.ProjectId != nil {
				entry.ProjectID = *choice.ProjectId
			}
			if choice.ProjectName != nil {
				entry.ProjectName = *choice.ProjectName
			}
			connection.Choices = append(connection.Choices, entry)
		}
		return connection, nil
	}
	return RepositoryConnection{}, errors.New("invalid repository connection response")
}
