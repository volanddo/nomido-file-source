package search_test

import (
	"context"
	"path/filepath"
	"strings"

	gateway "github.com/cs3org/go-cs3apis/cs3/gateway/v1beta1"
	userv1beta1 "github.com/cs3org/go-cs3apis/cs3/identity/user/v1beta1"
	sprovider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	revactx "github.com/opencloud-eu/reva/v3/pkg/ctx"
	"github.com/opencloud-eu/reva/v3/pkg/rgrpc/status"
	"github.com/opencloud-eu/reva/v3/pkg/rgrpc/todo/pool"
	cs3mocks "github.com/opencloud-eu/reva/v3/tests/cs3mocks/mocks"
	"github.com/stretchr/testify/mock"
	"google.golang.org/grpc"

	"github.com/opencloud-eu/opencloud/pkg/log"
	searchmsg "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/messages/search/v0"
	searchsvc "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/services/search/v0"
	"github.com/opencloud-eu/opencloud/services/search/pkg/aiclient"
	"github.com/opencloud-eu/opencloud/services/search/pkg/config"
	contentMocks "github.com/opencloud-eu/opencloud/services/search/pkg/content/mocks"
	"github.com/opencloud-eu/opencloud/services/search/pkg/hybrid"
	"github.com/opencloud-eu/opencloud/services/search/pkg/nomidostore"
	"github.com/opencloud-eu/opencloud/services/search/pkg/search"
	engineMocks "github.com/opencloud-eu/opencloud/services/search/pkg/search/mocks"
	"github.com/opencloud-eu/opencloud/services/search/pkg/vecindex"
)

type stubHybridEncoder struct {
	model string
	vec   []float32
}

func (e *stubHybridEncoder) Enabled() bool { return true }

func (e *stubHybridEncoder) Health(context.Context) (aiclient.Health, error) {
	return aiclient.Health{TextModel: e.model}, nil
}

func (e *stubHybridEncoder) TextEmbed(context.Context, string, []string, aiclient.Priority) (aiclient.TextEmbedding, error) {
	return aiclient.TextEmbedding{
		Model:      e.model,
		Embeddings: [][]float32{e.vec},
	}, nil
}

func (e *stubHybridEncoder) EmbedText(context.Context, string, aiclient.Priority) ([]float32, error) {
	return nil, nil
}

var _ = Describe("Nomidocloud hybrid search", func() {
	var (
		svc             *search.Service
		gatewayClient   *cs3mocks.GatewayAPIClient
		gatewaySelector pool.Selectable[gateway.GatewayAPIClient]
		indexClient     *engineMocks.Engine
		ctx             context.Context
		logger          = log.NopLogger()
		user            = &userv1beta1.User{Id: &userv1beta1.UserId{OpaqueId: "user-1"}}

		spaceA = &sprovider.StorageSpace{
			Id:        &sprovider.StorageSpaceId{OpaqueId: "storageid$space-a!space-a"},
			Root:      &sprovider.ResourceId{StorageId: "storageid", SpaceId: "space-a", OpaqueId: "space-a"},
			Name:      "Personal",
			SpaceType: "personal",
		}
		spaceB = &sprovider.StorageSpace{
			Id:        &sprovider.StorageSpaceId{OpaqueId: "storageid$space-b!space-b"},
			Root:      &sprovider.ResourceId{StorageId: "storageid", SpaceId: "space-b", OpaqueId: "space-b"},
			Name:      "Project",
			SpaceType: "project",
		}
	)

	makeMatch := func(spaceID, opaqueID, name string, score float32, count uint32) *searchmsg.Match {
		return &searchmsg.Match{
			Score: score,
			Entity: &searchmsg.Entity{
				Ref: &searchmsg.Reference{
					ResourceId: &searchmsg.ResourceID{
						StorageId: "storageid",
						SpaceId:   spaceID,
						OpaqueId:  spaceID,
					},
					Path: "./" + name,
				},
				Id: &searchmsg.ResourceID{
					StorageId: "storageid",
					SpaceId:   spaceID,
					OpaqueId:  opaqueID,
				},
				Name:             name,
				NomidoMatchCount: count,
			},
		}
	}

	BeforeEach(func() {
		pool.RemoveSelector("GatewaySelector" + "eu.opencloud.api.gateway")
		gatewayClient = &cs3mocks.GatewayAPIClient{}
		gatewaySelector = pool.GetSelector[gateway.GatewayAPIClient](
			"GatewaySelector",
			"eu.opencloud.api.gateway",
			func(grpc.ClientConnInterface) gateway.GatewayAPIClient {
				return gatewayClient
			},
		)

		ctx = revactx.ContextSetUser(context.Background(), user)
		indexClient = &engineMocks.Engine{}
		extractor := &contentMocks.Extractor{}
		svc = search.NewService(gatewaySelector, indexClient, extractor, nil, logger, &config.Config{})

		gatewayClient.On("ListStorageSpaces", mock.Anything, mock.Anything).Return(&sprovider.ListStorageSpacesResponse{
			Status:        status.NewOK(ctx),
			StorageSpaces: []*sprovider.StorageSpace{spaceA, spaceB},
		}, nil)
	})

	It("sorts across two spaces by fused score when hybrid is set", func() {
		dir := GinkgoT().TempDir()
		store, err := nomidostore.Open(dir)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(store.Close)

		vec, err := vecindex.Open(filepath.Join(dir, "vectors"), store.DB())
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(vec.Close)

		err = vec.Put("bge-m3", 3, "storageid$space-a!doc-a1", "storageid$space-a!space-a", "v1", []vecindex.Entry{
			{Vector: []float32{1, 0, 0}, Start: 0, End: 18},
		})
		Expect(err).ToNot(HaveOccurred())

		var spaceAQuery, spaceBQuery string
		indexClient.On("Search", mock.Anything, mock.MatchedBy(func(req *searchsvc.SearchIndexRequest) bool {
			return req.GetRef().GetResourceId().GetSpaceId() == "space-a"
		})).Run(func(args mock.Arguments) {
			spaceAQuery = args.Get(1).(*searchsvc.SearchIndexRequest).Query
		}).Return(&searchsvc.SearchIndexResponse{
			TotalMatches: 2,
			Matches: []*searchmsg.Match{
				makeMatch("space-a", "doc-a1", "Alpha.pdf", 1.0, 1),
				makeMatch("space-a", "doc-a2", "Beta.pdf", 0.5, 5),
			},
		}, nil)

		indexClient.On("Search", mock.Anything, mock.MatchedBy(func(req *searchsvc.SearchIndexRequest) bool {
			return req.GetRef().GetResourceId().GetSpaceId() == "space-b"
		})).Run(func(args mock.Arguments) {
			spaceBQuery = args.Get(1).(*searchsvc.SearchIndexRequest).Query
		}).Return(&searchsvc.SearchIndexResponse{
			TotalMatches: 2,
			Matches: []*searchmsg.Match{
				makeMatch("space-b", "doc-b1", "Gamma.pdf", 10.0, 4),
				makeMatch("space-b", "doc-b2", "Delta.pdf", 0.2, 1),
			},
		}, nil)

		enc := &stubHybridEncoder{model: "bge-m3", vec: []float32{1, 0, 0}}
		svc.SetHybrid(hybrid.NewSearcher(enc, vec, store.Texts(), config.AI{}, logger))

		res, err := svc.Search(ctx, &searchsvc.SearchRequest{Query: "budget"})
		Expect(err).ToNot(HaveOccurred())
		Expect(res).ToNot(BeNil())
		Expect(res.Matches).To(HaveLen(4))

		// spaceA query must include its vector ID; spaceB must not receive spaceA's vector ID.
		Expect(strings.Contains(spaceAQuery, `id:("storageid$space-a!doc-a1")`)).To(BeTrue())
		Expect(strings.Contains(spaceBQuery, `"storageid$space-a!doc-a1"`)).To(BeFalse())

		// doc-a1 hits both keyword (rank 2) and meaning (rank 1), so its fused score beats all single-list hits.
		Expect(res.Matches[0].Entity.Id.OpaqueId).To(Equal("doc-a1"))
		Expect(res.Matches[0].Entity.NomidoMatchKind).To(Equal("both"))
		Expect(res.Matches[0].Entity.NomidoMatchCount).To(Equal(uint32(1)))
		Expect(res.Matches[0].Score).To(BeNumerically("~", float32(1.0/62.0+1.0/61.0), 1e-6))

		// doc-b2 is keyword rank 2 in space-b (1/62), strictly below the rank-1 hits (1/61).
		Expect(res.Matches[3].Entity.Id.OpaqueId).To(Equal("doc-b2"))
		Expect(res.Matches[3].Entity.NomidoMatchKind).To(Equal("keyword"))
		Expect(res.Matches[3].Score).To(BeNumerically("~", float32(1.0/62.0), 1e-6))
	})

	It("leaves search behaviour unchanged when hybrid is not set", func() {
		indexClient.On("Search", mock.Anything, mock.MatchedBy(func(req *searchsvc.SearchIndexRequest) bool {
			return req.GetRef().GetResourceId().GetSpaceId() == "space-a"
		})).Return(&searchsvc.SearchIndexResponse{
			TotalMatches: 2,
			Matches: []*searchmsg.Match{
				makeMatch("space-a", "doc-a1", "Alpha.pdf", 1.0, 1),
				makeMatch("space-a", "doc-a2", "Beta.pdf", 0.5, 5),
			},
		}, nil)

		indexClient.On("Search", mock.Anything, mock.MatchedBy(func(req *searchsvc.SearchIndexRequest) bool {
			return req.GetRef().GetResourceId().GetSpaceId() == "space-b"
		})).Return(&searchsvc.SearchIndexResponse{
			TotalMatches: 1,
			Matches: []*searchmsg.Match{
				makeMatch("space-b", "doc-b1", "Gamma.pdf", 10.0, 2),
			},
		}, nil)

		res, err := svc.Search(ctx, &searchsvc.SearchRequest{Query: "budget"})
		Expect(err).ToNot(HaveOccurred())
		Expect(res).ToNot(BeNil())
		Expect(res.Matches).To(HaveLen(3))
		Expect([]string{
			res.Matches[0].Entity.Id.OpaqueId,
			res.Matches[1].Entity.Id.OpaqueId,
			res.Matches[2].Entity.Id.OpaqueId,
		}).To(Equal([]string{"doc-b1", "doc-a1", "doc-a2"}))
		Expect(res.Matches[0].Entity.NomidoMatchKind).To(BeEmpty())
	})
})
