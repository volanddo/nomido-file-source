package search

import (
	"context"

	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/opencloud-eu/reva/v3/pkg/storagespace"

	searchsvc "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/services/search/v0"
	"github.com/opencloud-eu/opencloud/services/search/pkg/hybrid"
)

// SetHybrid configures hybrid keyword and semantic search on the service.
func (s *Service) SetHybrid(h *hybrid.Searcher) {
	s.hybrid = h
}

func (s *Service) nomidoPrepare(ctx context.Context, query string) context.Context {
	if s.hybrid == nil {
		return ctx
	}
	return hybrid.WithPrepared(ctx, s.hybrid.Prepare(ctx, query))
}

func (s *Service) nomidoSearch(ctx context.Context, r *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error) {
	if s.hybrid == nil {
		return s.engine.Search(ctx, r)
	}
	p, ok := hybrid.PreparedFrom(ctx)
	if !ok {
		return s.engine.Search(ctx, r)
	}
	var rootID string
	if r.GetRef() != nil && r.GetRef().GetResourceId() != nil {
		rid := r.GetRef().GetResourceId()
		rootID = storagespace.FormatResourceID(&provider.ResourceId{
			StorageId: rid.GetStorageId(),
			SpaceId:   rid.GetSpaceId(),
			OpaqueId:  rid.GetOpaqueId(),
		})
	}
	return s.hybrid.Search(ctx, s.engine, r, rootID, p)
}
