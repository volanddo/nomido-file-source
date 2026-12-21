package search

import "context"

// NomidoServiceContext returns a context authenticated as the service account.
// The Nomidocloud indexing worker uses it to read resources.
func (s *Service) NomidoServiceContext() (context.Context, error) {
	return getAuthContext(s.serviceAccountID, s.gatewaySelector, s.serviceAccountSecret, s.logger)
}
