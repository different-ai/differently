package server

import (
	"context"
	"errors"
)

// The browser load simulator uses in-process fake pools and has no cloud credentials.
func (s *Server) configureWorkspaces(context.Context) error {
	if s.Config.Workspaces != nil && s.Workspaces == nil {
		return errors.New("workspace object storage needs a native Differently server")
	}
	return nil
}
