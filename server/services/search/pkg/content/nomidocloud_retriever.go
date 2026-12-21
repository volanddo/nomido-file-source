package content

import (
	"context"
	"errors"
	"io"
	"strings"

	gateway "github.com/cs3org/go-cs3apis/cs3/gateway/v1beta1"
	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/reva/v3/pkg/rgrpc/todo/pool"
)

// ErrResourceNotFound is returned by the retriever returned by NewCS3Retriever
// when the storage reports that the resource does not exist any more.
var ErrResourceNotFound = errors.New("resource not found")

type notFoundRetriever struct {
	inner Retriever
}

// NewCS3Retriever returns the CS3 retriever used by the Nomidocloud indexing worker.
func NewCS3Retriever(gatewaySelector pool.Selectable[gateway.GatewayAPIClient], logger log.Logger, insecure bool) Retriever {
	return notFoundRetriever{inner: newCS3Retriever(gatewaySelector, logger, insecure)}
}

// Retrieve downloads the resource and maps "not found" failures to ErrResourceNotFound.
func (r notFoundRetriever) Retrieve(ctx context.Context, rID *provider.ResourceId) (io.ReadCloser, error) {
	rc, err := r.inner.Retrieve(ctx, rID)
	if err == nil {
		return rc, nil
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "not found") || strings.Contains(msg, "statuscode 404") {
		return nil, ErrResourceNotFound
	}
	return nil, err
}
