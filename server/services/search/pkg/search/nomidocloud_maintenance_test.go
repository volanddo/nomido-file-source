package search_test

import (
	"context"

	gateway "github.com/cs3org/go-cs3apis/cs3/gateway/v1beta1"
	sprovider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/opencloud-eu/reva/v3/pkg/rgrpc/todo/pool"
	cs3mocks "github.com/opencloud-eu/reva/v3/tests/cs3mocks/mocks"
	"github.com/stretchr/testify/mock"
	"google.golang.org/grpc"

	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/services/search/pkg/config"
	contentMocks "github.com/opencloud-eu/opencloud/services/search/pkg/content/mocks"
	"github.com/opencloud-eu/opencloud/services/search/pkg/search"
	engineMocks "github.com/opencloud-eu/opencloud/services/search/pkg/search/mocks"
)

type knownEngine struct {
	*engineMocks.Engine
	known map[string]bool
}

func (e *knownEngine) NomidoKnownIDs(ids []string) (map[string]bool, error) {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = e.known[id]
	}
	return out, nil
}

var _ = Describe("Nomidocloud maintenance wiring", func() {
	var (
		gatewaySelector pool.Selectable[gateway.GatewayAPIClient]
		indexClient     *engineMocks.Engine
		svc             *search.Service
	)

	BeforeEach(func() {
		pool.RemoveSelector("GatewaySelector" + "eu.opencloud.api.gateway")
		gatewayClient := &cs3mocks.GatewayAPIClient{}
		gatewaySelector = pool.GetSelector[gateway.GatewayAPIClient](
			"GatewaySelector",
			"eu.opencloud.api.gateway",
			func(grpc.ClientConnInterface) gateway.GatewayAPIClient {
				return gatewayClient
			},
		)
		indexClient = &engineMocks.Engine{}
		indexClient.On("DocCount").Return(uint64(0), nil).Maybe()
		svc = search.NewService(gatewaySelector, indexClient, &contentMocks.Extractor{}, nil, log.NopLogger(), &config.Config{})
	})

	It("PurgeItem forgets the resource after a successful engine purge", func() {
		indexClient.On("Purge", "st$sp!op", false).Return(nil)
		var gotResource, gotSpace string
		svc.SetNomidoForget(func(resourceID, spaceRootID string) {
			gotResource, gotSpace = resourceID, spaceRootID
		})
		svc.PurgeItem(&sprovider.Reference{ResourceId: &sprovider.ResourceId{StorageId: "st", SpaceId: "sp", OpaqueId: "op"}})
		Expect(gotResource).To(Equal("st$sp!op"))
		Expect(gotSpace).To(Equal(""))
		indexClient.AssertExpectations(GinkgoT())
	})

	It("PurgeItem does not forget when the engine purge fails", func() {
		indexClient.On("Purge", mock.Anything, false).Return(context.DeadlineExceeded)
		called := false
		svc.SetNomidoForget(func(string, string) { called = true })
		svc.PurgeItem(&sprovider.Reference{ResourceId: &sprovider.ResourceId{StorageId: "st", SpaceId: "sp", OpaqueId: "op"}})
		Expect(called).To(BeFalse())
	})

	It("PurgeSpace forgets the whole space after a successful engine purge", func() {
		indexClient.On("PurgeSpace", "st$sp!sp").Return(nil)
		var gotResource, gotSpace string
		svc.SetNomidoForget(func(resourceID, spaceRootID string) {
			gotResource, gotSpace = resourceID, spaceRootID
		})
		Expect(svc.PurgeSpace(&sprovider.StorageSpaceId{OpaqueId: "st$sp!sp"})).To(Succeed())
		Expect(gotResource).To(Equal(""))
		Expect(gotSpace).To(Equal("st$sp!sp"))
		indexClient.AssertExpectations(GinkgoT())
	})

	It("NomidoKnownIDs delegates to an engine that implements it", func() {
		ke := &knownEngine{Engine: indexClient, known: map[string]bool{"a": true}}
		svc2 := search.NewService(gatewaySelector, ke, &contentMocks.Extractor{}, nil, log.NopLogger(), &config.Config{})
		known, err := svc2.NomidoKnownIDs([]string{"a", "b"})
		Expect(err).ToNot(HaveOccurred())
		Expect(known).To(Equal(map[string]bool{"a": true, "b": false}))
	})

	It("NomidoKnownIDs reports every id as known for engines without the method", func() {
		known, err := svc.NomidoKnownIDs([]string{"a", "b"})
		Expect(err).ToNot(HaveOccurred())
		Expect(known).To(Equal(map[string]bool{"a": true, "b": true}))
	})
})
