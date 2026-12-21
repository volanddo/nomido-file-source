// SPDX-License-Identifier: Apache-2.0

package staticroutes

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	rpcv1beta1 "github.com/cs3org/go-cs3apis/cs3/rpc/v1beta1"
	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	libregraph "github.com/opencloud-eu/libre-graph-api-go"
	pkgmiddleware "github.com/opencloud-eu/opencloud/pkg/middleware"
	"github.com/opencloud-eu/opencloud/pkg/nomidohome"
	settingssvc "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/services/settings/v0"
	settingsdefaults "github.com/opencloud-eu/opencloud/services/settings/pkg/store/defaults"
	revactx "github.com/opencloud-eu/reva/v3/pkg/ctx"
	"github.com/opencloud-eu/reva/v3/pkg/utils"
	microMetadata "go-micro.dev/v4/metadata"
	grpcMetadata "google.golang.org/grpc/metadata"
)

const (
	homeProvisioningMaxBodyBytes = 64 * 1024
	homeMovedMaxBodyBytes        = 16 * 1024
)

type homeUserProvisionRequest struct {
	Email          string `json:"email"`
	DisplayName    string `json:"display_name"`
	Name           string `json:"name"`
	Username       string `json:"username"`
	Role           string `json:"role"`
	AccountEnabled *bool  `json:"account_enabled"`
	Enabled        *bool  `json:"enabled"`
}

type homeMovedRequest struct {
	UserUUID string `json:"user_uuid"`
}

// isTrustedInternalRequest allows only direct loopback or RFC1918 private peers with no proxy/tunnel headers.
func isTrustedInternalRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	for _, hdr := range []string{"X-Webrtc-Tunnel", "Forwarded", "X-Forwarded-For"} {
		if len(r.Header.Values(hdr)) > 0 || strings.TrimSpace(r.Header.Get(hdr)) != "" {
			return false
		}
	}
	peer, ok := parseIPAddr(r.RemoteAddr)
	return ok && (peer.IsLoopback() || peer.IsPrivate())
}

func (s *StaticRouteHandler) currentHomeConfig() nomidohome.HomeConfig {
	return s.Config.NomidocloudHub.Home
}

func (s *StaticRouteHandler) authorizeHomeProvisioningRequest(r *http.Request) (int, string) {
	if !isTrustedInternalRequest(r) {
		return http.StatusForbidden, "FORBIDDEN"
	}
	expected := strings.TrimSpace(s.currentHomeConfig().ProvisioningToken)
	authHeader := r.Header.Get("Authorization")
	if expected == "" || !strings.HasPrefix(authHeader, "Bearer ") {
		return http.StatusUnauthorized, "UNAUTHORIZED"
	}
	got := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
	if subtle.ConstantTimeCompare([]byte(got), []byte(expected)) != 1 {
		return http.StatusUnauthorized, "UNAUTHORIZED"
	}
	return 0, ""
}

// HandlePutHomeUser implements PUT /internal/home/users/{user_uuid} for C-6 user provisioning.
func (s *StaticRouteHandler) HandlePutHomeUser(w http.ResponseWriter, r *http.Request) {
	if status, code := s.authorizeHomeProvisioningRequest(r); status != 0 {
		writeJSON(w, status, hubErrorResponse{Error: code})
		return
	}
	userUUID, ok := parseCanonicalUUIDParam(chi.URLParam(r, "user_uuid"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, hubErrorResponse{Error: "INVALID_USER_UUID"})
		return
	}
	var req homeUserProvisionRequest
	if err := decodeStrictJSON(w, r, homeProvisioningMaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, hubErrorResponse{Error: "INVALID_REQUEST"})
		return
	}
	email := strings.TrimSpace(req.Email)
	username := firstNonEmptyHomeStr(req.Username, email, userUUID)
	displayName := firstNonEmptyHomeStr(req.DisplayName, req.Name, username, email, userUUID)
	enabled := true
	if req.AccountEnabled != nil {
		enabled = *req.AccountEnabled
	} else if req.Enabled != nil {
		enabled = *req.Enabled
	}
	roleID := mapHomeRoleToBundleUUID(req.Role)

	if err := s.upsertHomeLibregraphUser(r.Context(), userUUID, username, displayName, email, enabled); err != nil {
		s.Logger.Error().Err(err).Str("user_uuid", userUUID).Msg("failed to upsert Home user in LibreGraph")
		writeJSON(w, http.StatusInternalServerError, hubErrorResponse{Error: "USER_PROVISION_FAILED"})
		return
	}
	if err := s.assignHomeUserRole(r.Context(), userUUID, roleID); err != nil {
		s.Logger.Error().Err(err).Str("user_uuid", userUUID).Msg("failed to assign Home user role")
		writeJSON(w, http.StatusInternalServerError, hubErrorResponse{Error: "ROLE_ASSIGNMENT_FAILED"})
		return
	}
	if enabled {
		if err := s.ensureHomePersonalSpace(r.Context(), userUUID); err != nil {
			s.Logger.Error().Err(err).Str("user_uuid", userUUID).Msg("failed to ensure Home personal space")
			writeJSON(w, http.StatusInternalServerError, hubErrorResponse{Error: "PERSONAL_SPACE_FAILED"})
			return
		}
	}
	if err := s.triggerHomeStorageRefresh(r.Context(), userUUID); err != nil {
		s.Logger.Error().Err(err).Str("user_uuid", userUUID).Msg("failed to refresh Home user storage")
		writeJSON(w, http.StatusBadGateway, hubErrorResponse{Error: "STORAGE_NOTIFY_FAILED"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user_uuid": userUUID, "role_id": roleID})
}

// HandleDeleteHomeUser implements DELETE /internal/home/users/{user_uuid} idempotently.
func (s *StaticRouteHandler) HandleDeleteHomeUser(w http.ResponseWriter, r *http.Request) {
	if status, code := s.authorizeHomeProvisioningRequest(r); status != 0 {
		writeJSON(w, status, hubErrorResponse{Error: code})
		return
	}
	userUUID, ok := parseCanonicalUUIDParam(chi.URLParam(r, "user_uuid"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, hubErrorResponse{Error: "INVALID_USER_UUID"})
		return
	}
	lgClient, err := s.serviceAccountLibregraphClient(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, hubErrorResponse{Error: "USER_DELETE_FAILED"})
		return
	}
	upd := libregraph.NewUserUpdate()
	upd.SetAccountEnabled(false)
	_, resp, err := lgClient.UserApi.UpdateUser(r.Context(), userUUID).UserUpdate(*upd).Execute()
	if resp != nil {
		resp.Body.Close()
	}
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			if refreshErr := s.triggerHomeStorageRefresh(r.Context(), userUUID); refreshErr != nil {
				s.Logger.Error().Err(refreshErr).Str("user_uuid", userUUID).Msg("failed to refresh Home user storage on delete")
				writeJSON(w, http.StatusBadGateway, hubErrorResponse{Error: "STORAGE_NOTIFY_FAILED"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user_uuid": userUUID, "deleted": false})
			return
		}
		writeJSON(w, http.StatusInternalServerError, hubErrorResponse{Error: "USER_DELETE_FAILED"})
		return
	}
	delResp, err := lgClient.UserApi.DeleteUser(r.Context(), userUUID).Execute()
	if delResp != nil {
		delResp.Body.Close()
	}
	if err != nil && (delResp == nil || delResp.StatusCode != http.StatusNotFound) {
		writeJSON(w, http.StatusInternalServerError, hubErrorResponse{Error: "USER_DELETE_FAILED"})
		return
	}
	if err := s.triggerHomeStorageRefresh(r.Context(), userUUID); err != nil {
		s.Logger.Error().Err(err).Str("user_uuid", userUUID).Msg("failed to refresh Home user storage on delete")
		writeJSON(w, http.StatusBadGateway, hubErrorResponse{Error: "STORAGE_NOTIFY_FAILED"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user_uuid": userUUID, "deleted": true})
}

// HandleHomeMoved implements POST /internal/home-moved for private peer storage move notifications.
func (s *StaticRouteHandler) HandleHomeMoved(w http.ResponseWriter, r *http.Request) {
	if !isTrustedInternalRequest(r) {
		writeJSON(w, http.StatusForbidden, hubErrorResponse{Error: "FORBIDDEN"})
		return
	}
	var req homeMovedRequest
	if err := decodeStrictJSON(w, r, homeMovedMaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, hubErrorResponse{Error: "INVALID_REQUEST"})
		return
	}
	userUUID, ok := parseCanonicalUUIDParam(req.UserUUID)
	if !ok {
		writeJSON(w, http.StatusBadRequest, hubErrorResponse{Error: "INVALID_USER_UUID"})
		return
	}
	if err := s.triggerHomeStorageRefresh(r.Context(), userUUID); err != nil {
		s.Logger.Error().Err(err).Str("user_uuid", userUUID).Msg("home-moved notification failed")
		writeJSON(w, http.StatusBadGateway, hubErrorResponse{Error: "STORAGE_NOTIFY_FAILED"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *StaticRouteHandler) invalidateStorageCache(userUUID string) {
	if s.HomeStorageClient != nil {
		s.HomeStorageClient.Invalidate(userUUID)
	}
}

func (s *StaticRouteHandler) serviceAccountLibregraphClient(ctx context.Context) (*libregraph.APIClient, error) {
	if s.GatewaySelector == nil || s.ServiceSelector == nil {
		return nil, errors.New("gateway or service selector not configured")
	}
	gw, err := s.GatewaySelector.Next()
	if err != nil {
		return nil, err
	}
	cs3Token, err := utils.GetServiceUserToken(ctx, gw, s.Config.ServiceAccount.ServiceAccountID, s.Config.ServiceAccount.ServiceAccountSecret)
	if err != nil {
		return nil, err
	}
	next, err := s.ServiceSelector.Select("eu.opencloud.web.graph")
	if err != nil {
		return nil, err
	}
	node, err := next()
	if err != nil {
		return nil, err
	}
	proto := firstNonEmptyHomeStr(node.Metadata["protocol"], "http")
	lgConf := libregraph.NewConfiguration()
	lgConf.Servers = libregraph.ServerConfigurations{{URL: fmt.Sprintf("%s://%s/graph", proto, node.Address)}}
	lgConf.DefaultHeader = map[string]string{revactx.TokenHeader: cs3Token}
	return libregraph.NewAPIClient(lgConf), nil
}

func (s *StaticRouteHandler) upsertHomeLibregraphUser(ctx context.Context, userUUID, username, displayName, email string, enabled bool) error {
	lgClient, err := s.serviceAccountLibregraphClient(ctx)
	if err != nil {
		return err
	}
	existing, resp, err := lgClient.UserApi.GetUser(ctx, userUUID).Execute()
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil && existing != nil {
		return updateHomeLibregraphUser(ctx, lgClient, userUUID, username, displayName, email, enabled, existing)
	}
	if resp == nil || resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("lookup user %s: %w", userUUID, err)
	}
	newUser := libregraph.NewUser(displayName, username)
	newUser.SetId(userUUID)
	newUser.SetAccountEnabled(enabled)
	if email != "" {
		newUser.SetMail(email)
	}
	_, createResp, createErr := lgClient.UsersApi.CreateUser(ctx).User(*newUser).Execute()
	if createResp != nil {
		createResp.Body.Close()
	}
	if createErr != nil {
		if createResp != nil && createResp.StatusCode == http.StatusConflict {
			return updateHomeLibregraphUser(ctx, lgClient, userUUID, username, displayName, email, enabled, nil)
		}
		return fmt.Errorf("create user %s: %w", userUUID, createErr)
	}
	return nil
}

func updateHomeLibregraphUser(ctx context.Context, lgClient *libregraph.APIClient, userUUID, username, displayName, email string, enabled bool, existing *libregraph.User) error {
	upd := libregraph.NewUserUpdate()
	upd.SetDisplayName(displayName)
	upd.SetAccountEnabled(enabled)
	if email != "" {
		upd.SetMail(email)
	}
	if username != "" && (existing == nil || existing.GetOnPremisesSamAccountName() != username) {
		upd.SetOnPremisesSamAccountName(username)
	}
	_, updResp, err := lgClient.UserApi.UpdateUser(ctx, userUUID).UserUpdate(*upd).Execute()
	if updResp != nil {
		updResp.Body.Close()
	}
	return err
}

func (s *StaticRouteHandler) assignHomeUserRole(ctx context.Context, userUUID, roleID string) error {
	if s.RoleService == nil {
		return nil
	}
	roleCtx := microMetadata.Set(ctx, pkgmiddleware.AccountID, userUUID)
	if s.GatewaySelector != nil && s.Config.ServiceAccount.ServiceAccountID != "" {
		gw, err := s.GatewaySelector.Next()
		if err != nil {
			return err
		}
		adminCtx, err := utils.GetServiceUserContext(s.Config.ServiceAccount.ServiceAccountID, gw, s.Config.ServiceAccount.ServiceAccountSecret)
		if err != nil {
			return err
		}
		roleCtx = microMetadata.Set(adminCtx, pkgmiddleware.AccountID, s.Config.ServiceAccount.ServiceAccountID)
	}
	existing, err := s.RoleService.ListRoleAssignments(roleCtx, &settingssvc.ListRoleAssignmentsRequest{AccountUuid: userUUID})
	if err == nil && len(existing.GetAssignments()) == 1 && existing.GetAssignments()[0].GetRoleId() == roleID {
		return nil
	}
	_, err = s.RoleService.AssignRoleToUser(roleCtx, &settingssvc.AssignRoleToUserRequest{AccountUuid: userUUID, RoleId: roleID})
	return err
}

func (s *StaticRouteHandler) ensureHomePersonalSpace(ctx context.Context, userUUID string) error {
	if s.UserProvider == nil || s.GatewaySelector == nil {
		return nil
	}
	_, cs3Token, err := s.UserProvider.GetUserByClaims(ctx, "userid", userUUID)
	if err != nil {
		return fmt.Errorf("authenticate user %s for CreateHome: %w", userUUID, err)
	}
	gw, err := s.GatewaySelector.Next()
	if err != nil {
		return err
	}
	res, err := gw.CreateHome(grpcMetadata.AppendToOutgoingContext(ctx, revactx.TokenHeader, cs3Token), &provider.CreateHomeRequest{})
	if err != nil {
		return err
	}
	if code := res.GetStatus().GetCode(); code != rpcv1beta1.Code_CODE_OK && code != rpcv1beta1.Code_CODE_ALREADY_EXISTS {
		return fmt.Errorf("CreateHome returned status %s: %s", code, res.GetStatus().GetMessage())
	}
	return nil
}

func (s *StaticRouteHandler) triggerHomeStorageRefresh(ctx context.Context, userUUID string) error {
	if err := nomidohome.NotifyHomeMoved(ctx, userUUID); err != nil {
		return err
	}
	s.invalidateStorageCache(userUUID)
	notifyURL := strings.TrimSpace(s.currentHomeConfig().StorageNotifyURL)
	if notifyURL == "" {
		return nil
	}
	payload, err := json.Marshal(homeMovedRequest{UserUUID: userUUID})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, notifyURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if s.HomeHTTPClient != nil {
		c.Transport = s.HomeHTTPClient.Transport
		if s.HomeHTTPClient.Timeout > 0 {
			c.Timeout = s.HomeHTTPClient.Timeout
		}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("storage notify returned status %d", resp.StatusCode)
	}
	return nil
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing JSON content")
	}
	return nil
}

func parseCanonicalUUIDParam(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) != 36 {
		return "", false
	}
	parsed, err := uuid.Parse(trimmed)
	if err != nil || !strings.EqualFold(trimmed, parsed.String()) {
		return "", false
	}
	return parsed.String(), true
}

func mapHomeRoleToBundleUUID(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "super_admin", "admin", "owner":
		return settingsdefaults.BundleUUIDRoleAdmin
	default:
		return settingsdefaults.BundleUUIDRoleUser
	}
}

func parseIPAddr(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.Trim(s, "[]")
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap().WithZone(""), true
}

func firstNonEmptyHomeStr(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
