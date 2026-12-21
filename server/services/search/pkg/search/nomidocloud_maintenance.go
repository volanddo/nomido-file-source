package search

import (
	"context"
	"fmt"

	rpc "github.com/cs3org/go-cs3apis/cs3/rpc/v1beta1"
	storageProvider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
)

// NomidoListSpaces lists all storage spaces as the service account. The
// backfill and the sweeper use it and never act for a user.
func (s *Service) NomidoListSpaces(_ context.Context) ([]*storageProvider.StorageSpace, error) {
	serviceCtx, err := getAuthContext(s.serviceAccountID, s.gatewaySelector, s.serviceAccountSecret, s.logger)
	if err != nil {
		return nil, err
	}
	gatewayClient, err := s.gatewaySelector.Next()
	if err != nil {
		return nil, err
	}
	res, err := gatewayClient.ListStorageSpaces(serviceCtx, &storageProvider.ListStorageSpacesRequest{})
	if err != nil {
		return nil, err
	}
	if res.GetStatus().GetCode() != rpc.Code_CODE_OK {
		return nil, fmt.Errorf("list storage spaces: %s", res.GetStatus().GetMessage())
	}
	return res.GetStorageSpaces(), nil
}

// NomidoKnownIDs asks the engine which of the given resource ids still have a
// document in the index. Engines without NomidoKnownIDs report every id as
// known, so the sweep keeps their cache entries.
func (s *Service) NomidoKnownIDs(ids []string) (map[string]bool, error) {
	if k, ok := s.engine.(interface {
		NomidoKnownIDs([]string) (map[string]bool, error)
	}); ok {
		return k.NomidoKnownIDs(ids)
	}
	known := make(map[string]bool, len(ids))
	for _, id := range ids {
		known[id] = true
	}
	return known, nil
}

// SetNomidoForget sets the callback that PurgeItem and PurgeSpace run after a
// successful engine purge, to drop the cached text, the vectors and the
// queued AI jobs of the purged resource (or of the whole space).
func (s *Service) SetNomidoForget(f func(resourceID, spaceRootID string)) {
	s.forget = f
}

func (s *Service) nomidoForget(resourceID, spaceRootID string) {
	if s.forget != nil {
		s.forget(resourceID, spaceRootID)
	}
}
