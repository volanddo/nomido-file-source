# Upstream sources

Imported 2026-11-19 from the OpenCloud project. The pinned versions are recorded in `UPSTREAM.lock.json`.

| Name | Upstream URL | Tag | Commit | Licence | Licence file path |
| :--- | :--- | :--- | :--- | :--- | :--- |
| server | https://github.com/opencloud-eu/opencloud | v9.2.0 | 8b4139136232a5feac39c24be9a7a03d46c67bfc | Apache-2.0 | server/LICENSE |
| web | https://github.com/opencloud-eu/web | v8.3.0 | ce856ac246eaafb63fe2d7d78402168d668f3376 | AGPL-3.0 | web/LICENSE |
| ios | https://github.com/opencloud-eu/ios | v1.2.7 | d979234238a16ba24b9447328928c12dbc654c1a | GPL-3.0 | ios/LICENSE |
| ios-sdk | https://github.com/opencloud-eu/ios-sdk | - | 1e9f18e316e57c045fa132a7f4cba05b3797e926 | GPL-3.0 | ios/ios-sdk/LICENSE |
| android | https://github.com/opencloud-eu/android | v1.2.0 | 7c73c9999cc9445395cd04fe3fbb2876306c74e2 | GPL-2.0 | android/LICENSE.txt |
| desktop | https://github.com/opencloud-eu/desktop | v4.0.0 | 9f701e6db2e101cb3247d3331647a60266e83b0f | GPL-2.0 | desktop/COPYING |

## Import method

- The lock file `UPSTREAM.lock.json` pins every component (repo, tag, commit, destination, licence and strip list).
- The importer is `scripts/upstream/import_upstream.py` with the subcommands `fetch`, `strip` and `verify` (`verify` also takes `--stage pristine|stripped`), each taking a component name or `--all`.
- `fetch` downloads the pinned commit. Expected trees come from the GitHub git tree API at that commit. Codeload archives honour `export-ignore` and `export-subst`, so `fetch` repairs those paths from git blobs (desktop: 4 paths repaired).
- Each component is committed twice: a pristine import commit, then a strip commit that removes the entries listed below. The pairs (pristine, strip) are:

| Component | Pristine commit | Strip commit |
| :--- | :--- | :--- |
| server | c43d3a8f | 7af2b6f3 |
| web | 46c33f02 | 240ecb96 |
| ios | ea22113f | 8ba2a74a |
| ios-sdk | f1808717 | 12cb7235 |
| android | 6041162f | 92fcce7f |
| desktop | 2c691a6f | 98015159 |

- `verify` defaults to `--source git` (index); use `--source worktree` for a pristine import that is not yet staged.
- Nomidocloud-owned files kept next to upstream files (`local` in `UPSTREAM.lock.json`): `AGENTS.md`, `CLAUDE.md`, and `index.md` in server, web, ios, android and desktop (ios-sdk has none), plus `services/web/pkg/config/defaults/nomidocloud_branding_test.go` in server and `packages/web-runtime/src/components/NomidocloudSourceOffer.vue` + `packages/web-runtime/tests/unit/components/NomidocloudSourceOffer.spec.ts` + `packages/web-pkg/src/http/nomidocloudHttpInterceptors.ts` in web. `patched` lists upstream files edited in place; each is a row of the table under `## Local modifications`.
- To see exactly what was stripped, run `git diff <pristine> <strip> -- <dir>` with the pair above, for example `git diff c43d3a8f 7af2b6f3 -- server`.

## What was removed

### server (strip entries)
- `.github` (15 files): upstream CI, release and signing automation.
- `.woodpecker.star` (1 file) and `.woodpecker.env` (1 file): upstream CI.
- `.agents` (2 files) and `.claude` (1 file, symlink): upstream agent configuration, replaced by Nomidocloud rules.
- `.codacy.yml` (1 file): upstream code-quality CI.
- `.backportrc.json` (1 file): upstream CI.
- `.oss-scanner` (2 files): upstream CI.
- `vendor` (11873 files): Go module vendoring. Regenerate exactly with `go mod vendor` (inputs `go.mod` and `go.sum`).

### web (strip entries)
- `.github` (7 files), `.woodpecker.star` (1 file), `.woodpecker.env` (1 file), `.renovaterc.json` (1 file), `.backportrc.json` (1 file): upstream CI and dependency automation.
- `AGENTS.md` (1 file) and `CLAUDE.md` (1 file): upstream agent configuration, replaced by Nomidocloud rules.

### ios (strip entries)
- `.github` (6 files): upstream CI.
- `fastlane` (305 files): App Store metadata and lanes.
- `.tx` (1 file): Transifex translation sync config.
- `.gitmodules` (1 file): submodule pointer. ios-sdk is vendored as plain files at `ios/ios-sdk`.

### ios-sdk (strip entries)
- `.github` (4 files): upstream CI.
- `.tx` (1 file): Transifex translation sync config.

### android (strip entries)
- `.github` (6 files): upstream CI.
- `.tx` (1 file): Transifex translation sync config.
- `fastlane` (11 files): Play Store metadata and lanes.

### desktop (strip entries)
- `.github` (11 files): upstream CI.
- `.woodpecker` (8 files): upstream CI.
- `.signpath` (1 file): code-signing automation.
- `.tx` (1 file): Transifex translation sync config.
- `.gitmodules` (1 file): submodule pointer, which was empty.

## Licences

- server: Apache-2.0 (`server/LICENSE`).
- web: AGPL-3.0 (`web/LICENSE`). Network-served modifications must offer their corresponding source under AGPL-3.0 §13; implemented by `web/packages/web-runtime/src/components/NomidocloudSourceOffer.vue` using `web/packages/web-runtime/src/helpers/nomidocloudSourceUrl.ts` (linking to `https://github.com/volanddo/nomido-file-source`, tagged `/tree/v<version>` for release builds) and mounted in `PlainShell.vue`, `SidebarNav.vue`, and `UserMenu.vue`.
- ios and ios-sdk: GPL-3.0 (`ios/LICENSE`, `ios/ios-sdk/LICENSE`). Upstream iOS source headers carry the verbatim Apple App Store distribution exception notice: `For distribution utilizing Apple mechanisms please see https://opencloud.eu/contribute/iOS-license-exception/`.
- android: GPL-2.0 (`android/LICENSE.txt`).
- desktop: GPL-2.0 (`desktop/COPYING`).

## Known facts

- The iOS File Provider `ios/OpenCloud File Provider/FileProviderExtension.h` subclasses the legacy `NSFileProviderExtension`. Migration to `NSFileProviderReplicatedExtension` is plan 8.ios.1 (EPIC-1).

## Local modifications

| File | Change | Plan |
| :--- | :--- | :--- |
| `server/Dockerfile` | Run container as non-root `opencloud-user` (`1000:1000`) with writable `/var/lib/opencloud` and `/etc/opencloud` | 7.deploy.1 |
| `server/go.mod` | Add direct requirements `github.com/ledongthuc/pdf` (PDF text layer extraction) and `golang.org/x/sys` (vector index mmap) | 22.search.1 |
| `server/go.sum` | Checksums for `github.com/ledongthuc/pdf` | 22.search.1 |
| `server/pkg/clihelper/app.go` | Replace `OpenCloud GmbH <support@opencloud.eu>` with `Nomidocloud File` in CLI version string | 5.rename.1 |
| `server/pkg/log/log_test.go` | Set `AUTOMEMLIMIT=off` in `TestDeprecation` to avoid macOS cgroups warning on stdout | 5.rename.1 |
| `server/protogen/gen/opencloud/messages/search/v0/search.pb.go` | Regenerate Go protobuf bindings for `Entity` fields `nomido_match_count` and `nomido_match_kind` | 23.search.1 |
| `server/protogen/proto/opencloud/messages/search/v0/search.proto` | Add `nomido_match_count` (24) and `nomido_match_kind` (25) fields to `Entity` | 23.search.1 |
| `server/services/collaboration/pkg/config/defaults/defaultconfig.go` | Set default font `PreviewText` to `Nomidocloud File` | 5.rename.1 |
| `server/services/collaboration/pkg/font/service_test.go` | Compare decoded PNG images via `png.Decode` instead of raw compressed zlib bytes for Go 1.27 compatibility | 5.rename.1 |
| `server/services/frontend/pkg/config/defaults/defaultconfig.go` | Disable upstream `CheckForUpdates` default (`false`) | 5.rename.1 |
| `server/services/graph/pkg/config/defaults/defaultconfig.go` | Set default `Application.DisplayName` to `Nomidocloud File` | 5.rename.1 |
| `server/services/graph/pkg/identity/ldap.go` | Preserve explicit canonical UUID `user.Id` during LDAP user creation when `UseServerUUID` is false and reject invalid UUIDs | 12.home.1 |
| `server/services/graph/pkg/identity/ldap_test.go` | Add unit tests verifying explicit UUID preservation, auto-generation on empty ID, and invalid UUID rejection in LDAP `CreateUser` | 12.home.1 |
| `server/services/graph/pkg/service/v0/users.go` | Allow callers with full account management permissions to supply an explicit canonical UUID on `PostUser` for Home provisioning | 12.home.1 |
| `server/services/graph/pkg/service/v0/users_test.go` | Add `TestGraphCreateUserPreservesAdminSuppliedID` unit tests for explicit UUID provisioning permissions and validation | 12.home.1 |
| `server/services/idp/pkg/config/defaults/defaultconfig.go` | Clear `IdentifierDefaultLogoTargetURI`; rebrand OIDC client display names while preserving client IDs and `oc://` redirect URIs | 5.rename.1 |
| `server/services/idp/public/index.html` | Update page title to `Sign in - Nomidocloud File` | 5.rename.1 |
| `server/services/idp/public/static/favicon.ico` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 32.brand.1 |
| `server/services/idp/src/components/ResponsiveScreen.jsx` | Update logo alt text and footer slogan to `Nomidocloud File` | 5.rename.1 |
| `server/services/idp/src/images/favicon.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `server/services/idp/src/images/icon-lilac.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `server/services/idp/src/images/lico-icon.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `server/services/notifications/pkg/email/templates/html/img/opencloud-logo-dark.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `server/services/notifications/pkg/email/templates/html/img/opencloud-logo.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `server/services/notifications/pkg/email/templates/html/layout.html.tmpl` | Rebrand logo alt text and email footer to `Nomidocloud File` and remove `opencloud.eu` link | 5.rename.1 |
| `server/services/notifications/pkg/email/templates/text/email.text.tmpl` | Rebrand plain-text email footer to `Nomidocloud File` and remove `opencloud.eu` URL | 5.rename.1 |
| `server/services/notifications/pkg/service/service_test.go` | Update expected plain-text email footer in notification service unit tests | 5.rename.1 |
| `server/services/proxy/pkg/command/server.go` | Wire Hub verifier, entitlement store, `RoleService`, `WithPreserveSubjectID`, `NewHomeOIDCAuthenticator`, and `NomidocloudVersionGuard` in proxy server command | 6.hub.1, 12.home.1, 13.web.1, 17.server.1 |
| `server/services/proxy/pkg/config/config.go` | Add `NomidocloudHub` configuration section to proxy `Config` | 6.hub.1 |
| `server/services/proxy/pkg/config/csp.yaml` | Remove `update.opencloud.eu` and `raw.githubusercontent.com/opencloud-eu/awesome-apps/` from CSP directives; allow `nomidocloud.com` / `*.nomidocloud.com` in `frame-ancestors` and `https://*.nomidocloud.com` / `wss://*.nomidocloud.com` in `connect-src` | 5.rename.1, 13.web.1 |
| `server/services/proxy/pkg/config/defaults/defaultconfig.go` | Set `NomidocloudHub` defaults and policy exemptions for `/api/auth/hub-sso`, `/api/v1/entitlements/status`, `/health`, `/api/version`, `/internal/home/`, and `/internal/home-moved` | 6.hub.1, 7.deploy.1, 12.home.1, 17.server.1 |
| `server/services/proxy/pkg/config/parser/parse.go` | Validate `NomidocloudHub` config and mount Hub authenticator and entitlement middleware | 6.hub.1 |
| `server/services/proxy/pkg/staticroutes/staticroutes.go` | Register `/health`, `/api/version`, `/api/auth/hub-sso`, `/api/v1/entitlements/status`, `/internal/home/users/{user_uuid}`, and `/internal/home-moved` static routes with Home provisioning and Hub SSO dependencies | 6.hub.1, 7.deploy.1, 12.home.1, 17.server.1 |
| `server/services/proxy/pkg/user/backend/cs3.go` | Preserve valid UUID `sub` claims via `WithPreserveSubjectID` / Home & Hub issuers, guard nil HTTP responses, and look up existing users by explicit ID | 12.home.1 |
| `server/services/search/pkg/bleve/backend.go` | Enable `IncludeLocations` on Bleve search requests and populate `Entity.NomidoMatchCount` from content term hits | 23.search.1 |
| `server/services/search/pkg/bleve/index.go` | Add `asciifolding` char filter to the `words` analyzer for case- and accent-insensitive matching | 23.search.1 |
| `server/services/search/pkg/bleve/testdata/mapping.golden.json` | Update golden index mapping snapshot with `asciifolding` in the `words` analyzer | 23.search.1 |
| `server/services/search/pkg/command/server.go` | Wire the `nomido` extractor (Nomidocloud store, vector index, AI client, indexing worker), attach `hybrid.NewSearcher` via `ss.SetHybrid`, the purge forget callback via `ss.SetNomidoForget`, and run the backfill/model-change/sweep maintenance runner | 22.search.1, 23.search.1, 24.search.1 |
| `server/services/search/pkg/config/config.go` | Add the `AI` configuration section (nomido-ai service) | 22.search.1 |
| `server/services/search/pkg/config/content.go` | Document the `nomido` extractor type in the `SEARCH_EXTRACTOR_TYPE` description | 22.search.1 |
| `server/services/search/pkg/config/defaults/defaultconfig.go` | Default extractor type `nomido` and the `AI` defaults | 22.search.1 |
| `server/services/search/pkg/config/parser/parse.go` | Validate the `AI` configuration with `ValidateAI` | 22.search.1 |
| `server/services/search/pkg/search/search.go` | Bump `SchemaVersion` from 5 to 6 for the breaking `asciifolding` analyzer change | 23.search.1 |
| `server/services/search/pkg/search/service.go` | Add `hybrid *hybrid.Searcher` field and wire `nomidoPrepare` / `nomidoSearch` into `Search` and `searchIndex`; add the `forget` callback field and call it from `PurgeItem` / `PurgeSpace` after a successful engine purge | 23.search.1, 24.search.1 |
| `server/services/storage-users/pkg/command/server.go` | Validate `nomidohome` config and register Home storage move notification handler when `homeposix` driver is active | 12.home.1 |
| `server/services/storage-users/pkg/revaconfig/config.go` | Switch `storageprovider` and `dataprovider` driver to `homeposix` (`homefs.DriverName`) when Home multi-location storage is enabled | 12.home.1 |
| `server/services/storage-users/pkg/revaconfig/drivers.go` | Add `HomePosix` revaconfig builder setting `personalspacepath_template`, `generalspacepath_template` (C-3 unified `homes/<user_uuid>/` and `shared/workspaces/<space_id>/` layout) and `home_internal_url` | 12.home.1, 19.storage.1 |
| `server/services/storage-users/pkg/revaconfig/drivers_test.go` | Add `TestHomePosixTemplates` asserting the C-3 `homes/{{.User.Id.OpaqueId}}` and `shared/workspaces/{{.SpaceId}}` templates and the `homeposix` storageprovider/dataprovider wiring | 19.storage.1 |
| `server/services/web/assets/themes/opencloud/assets/favicon.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `server/services/web/assets/themes/opencloud/assets/logo-lilac-mobile.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `server/services/web/assets/themes/opencloud/assets/logo-lilac.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `server/services/web/assets/themes/opencloud/assets/logo-petrol-mobile.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `server/services/web/assets/themes/opencloud/assets/logo-petrol.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `server/services/web/assets/themes/opencloud/theme.json` | Set `common.name` and `common.slogan` to `Nomidocloud File` | 5.rename.1 |
| `server/services/web/pkg/assets/server.go` | Serve `.build-id` with `Cache-Control: no-store` and hashed `/assets/` with `Cache-Control: public, max-age=31536000, immutable` | 13.web.1 |
| `server/services/web/pkg/assets/server_test.go` | Add `TestAssetsCacheHeaders` verifying cache headers for `/assets/`, `index.html`, `oidc-*.html`, and `.build-id` | 13.web.1 |
| `server/services/web/pkg/config/defaults/defaultconfig.go` | Default `DisableFeedbackLink` and `DisableSponsorLink` to `true` | 5.rename.1 |
| `server/services/webdav/pkg/service/v0/search.go` | Emit `oc:nomido-match-count` and `oc:nomido-match-kind` REPORT properties when `NomidoMatchKind` is set | 23.search.1 |
| `server/services/webfinger/pkg/config/defaults/defaultconfig.go` | Set default WebFinger English title to `Nomidocloud File` | 5.rename.1 |
| `web/packages/design-system/src/assets/images/icon-lilac.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `web/packages/design-system/src/assets/images/icon-petrol.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `web/packages/web-app-admin-settings/src/components/General/InfoSection.vue` | Update admin info logo alt text to `Nomidocloud File logo` | 5.rename.1 |
| `web/packages/web-app-files/src/components/CreateOrUploadMenu.vue` | Disable file/folder creation and upload actions when entitlement write-lock is active | 6.hub.1 |
| `web/packages/web-app-files/src/components/Search/List.vue` | Mount `NomidocloudSearchMatchInfo` inside `#additionalResourceContent` for search result rows | 25.web.1 |
| `web/packages/web-app-files/src/composables/actions/files/useFileActionsCreateNewFile.ts` | Guard new file action against entitlement write-lock | 6.hub.1 |
| `web/packages/web-app-files/src/composables/actions/files/useFileActionsCreateNewFolder.ts` | Guard new folder action against entitlement write-lock | 6.hub.1 |
| `web/packages/web-app-files/src/composables/actions/files/useFileActionsCreateNewShortcut.ts` | Guard new shortcut action against entitlement write-lock | 6.hub.1 |
| `web/packages/web-app-files/src/composables/openXchange/renderContactShareEmail.ts` | Rebrand contact share email footer and remove `opencloud.eu` link | 5.rename.1 |
| `web/packages/web-app-files/src/composables/useFileUpload.ts` | Guard upload flow against entitlement write-lock and surface `ENTITLEMENT_REQUIRED` message | 6.hub.1 |
| `web/packages/web-app-files/src/extensions.ts` | Block upload extensions when entitlement write-lock is active | 6.hub.1 |
| `web/packages/web-app-files/src/views/spaces/GenericSpace.vue` | Guard dropzone upload and file actions when entitlement write-lock is active | 6.hub.1 |
| `web/packages/web-app-files/tests/unit/components/Search/List.spec.ts` | Add unit test verifying `NomidocloudSearchMatchInfo` is rendered in `#additionalResourceContent` | 25.web.1 |
| `web/packages/web-app-files/tests/unit/composables/openXchange/renderContactShareEmail.spec.ts` | Update contact share email unit test expectations for `Nomidocloud File` footer | 5.rename.1 |
| `web/packages/web-app-rclone-crypt/src/components/VaultSetup.vue` | Replace `OpenCloud` copy with `Nomidocloud File` in vault passphrase helper | 5.rename.1 |
| `web/packages/web-app-search/src/portals/SearchBar.vue` | Use `SEARCH_DEBOUNCE_MS` (`150`) from `nomidocloudSearchConfig.ts` for search input debounce | 25.web.1 |
| `web/packages/web-client/src/helpers/resource/types.ts` | Add `NomidoMatchKind`, `nomidoMatchCount`, and `nomidoMatchKind` to `SearchResource` | 25.web.1 |
| `web/packages/web-client/src/sse/index.ts` | Close `SSEAdapter` immediately without retrying when `/notifications/sse` returns HTTP `501` | 13.web.1 |
| `web/packages/web-client/src/webdav/client/dav.ts` | Dispatch `nomido:client-outdated` (`DAV_CLIENT_OUTDATED_EVENT`) on HTTP `426` responses; the version header arrives through the existing `headers` getter | 13.web.1 |
| `web/packages/web-client/src/webdav/constants/dav.ts` | Add `nomidoMatchCount` and `nomidoMatchKind` WebDAV `DavProperty` constants | 25.web.1 |
| `web/packages/web-client/src/webdav/index.ts` | Re-export `DAV_CLIENT_OUTDATED_EVENT` for `web-pkg` | 13.web.1 |
| `web/packages/web-client/src/webdav/search.ts` | Map `oc:nomido-match-count` and `oc:nomido-match-kind` onto `SearchResource` via `toNomidoMatch` | 25.web.1 |
| `web/packages/web-container/img/favicon.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `web/packages/web-container/img/opencloud-icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 28.brand.1, 32.brand.1 |
| `web/packages/web-container/manifest.json` | Set PWA `name` and `short_name` to `Nomidocloud File` | 5.rename.1 |
| `web/packages/web-pkg/src/components/Search/ResourcePreview.vue` | Mount `NomidocloudSearchMatchInfo` under `SearchHighlights` in search preview rows | 25.web.1 |
| `web/packages/web-pkg/src/components/Search/index.ts` | Export `NomidocloudSearchMatchInfo` from Search components barrel | 25.web.1 |
| `web/packages/web-pkg/src/composables/piniaStores/index.ts` | Export `useNomidocloudEntitlementStore` and types | 6.hub.1 |
| `web/packages/web-pkg/src/helpers/versions.ts` | Rebrand `getWebVersion` and `getBackendVersion` fallback product name to `Nomidocloud File` | 5.rename.1 |
| `web/packages/web-pkg/src/http/client.ts` | Calls `attachNomidoVersionInterceptors` from the new `nomidocloudHttpInterceptors.ts` to attach `X-Nomido-Web-Version` request header and HTTP `426 CLIENT_OUTDATED` response interceptor on `HttpClient` | 13.web.1 |
| `web/packages/web-pkg/src/index.ts` | Export `nomidocloudAppOrigin` and `nomidocloudVersionCheck` services from `web-pkg` | 13.web.1 |
| `web/packages/web-pkg/src/services/client/client.ts` | Wire `X-Nomido-Web-Version` and `426 CLIENT_OUTDATED` handling across Graph, OCS, OX, SSE, DAV, and request headers; registers `registerDavVersionOutdatedListener` and wraps headers with `withWebVersionHeader` | 13.web.1 |
| `web/packages/web-pkg/src/services/index.ts` | Export Nomidocloud connection mode, LAN discovery, and WebRTC tunnel services | 7.deploy.1 |
| `web/packages/web-pkg/tests/unit/components/Search/ResourcePreview.spec.ts` | Add unit test verifying `NomidocloudSearchMatchInfo` is rendered with the search result resource | 25.web.1 |
| `web/packages/web-pkg/tests/unit/components/Search/__snapshots__/ResourcePreview.spec.ts.snap` | Update `ResourcePreview` snapshot with `<nomidocloud-search-match-info-stub>` | 25.web.1 |
| `web/packages/web-pkg/tests/unit/helpers/datetime.spec.ts` | Match ASCII space or narrow no-break space before `PM` for Node 26 ICU compatibility | 5.rename.1 |
| `web/packages/web-pkg/tests/unit/helpers/versions.spec.ts` | Update version helper unit tests for `Nomidocloud File` | 5.rename.1 |
| `web/packages/web-runtime/src/App.vue` | Render `NomidocloudAppOriginError` / `NomidocloudVersionUpdateBanner` and run `initWebVersionCheck` + app-origin bootstrap retry on mount | 13.web.1 |
| `web/packages/web-runtime/src/components/PlainShell.vue` | Mount `NomidocloudSourceOffer` AGPL-3.0 §13 source offer in plain shell footer | 5.rename.1 |
| `web/packages/web-runtime/src/components/SidebarNav/SidebarNav.vue` | Mount `NomidocloudSourceOffer` AGPL-3.0 §13 source offer in sidebar footer | 5.rename.1 |
| `web/packages/web-runtime/src/components/SidebarNav/SupportCard.vue` | Neutralize upstream sponsor/Matomo support card | 5.rename.1 |
| `web/packages/web-runtime/src/components/Topbar/FeedbackLink.vue` | Clear default `opencloud.eu` feedback URL and hide component when `href` is empty | 5.rename.1 |
| `web/packages/web-runtime/src/components/Topbar/UserMenu.vue` | Mount `NomidocloudSourceOffer` AGPL-3.0 §13 source offer in user menu | 5.rename.1 |
| `web/packages/web-runtime/src/composables/layout/useLayout.ts` | Fetch entitlement status on authenticated layout initialization | 6.hub.1 |
| `web/packages/web-runtime/src/index.ts` | Export Hub auth helpers and components; trigger `/__nomido/session` app-origin bootstrap on `isAppOriginHost()` | 6.hub.1, 13.web.1 |
| `web/packages/web-runtime/src/layouts/Application.vue` | Render `NomidocloudEntitlementBanner` above workspace content | 6.hub.1 |
| `web/packages/web-runtime/src/pages/login.vue` | Render `NomidocloudHubLoginForm` on login page with OIDC fallback | 6.hub.1 |
| `web/packages/web-runtime/src/pages/missingOrInvalidConfig.vue` | Replace `OpenCloud server` copy with `Nomidocloud File server` | 5.rename.1 |
| `web/packages/web-runtime/tests/unit/components/SidebarNav/SidebarNav.spec.ts` | Stub `NomidocloudSourceOffer` and update backend version assertion to `Nomidocloud File` | 5.rename.1 |
| `web/packages/web-runtime/tests/unit/components/SidebarNav/SupportCard.spec.ts` | Assert `SupportCard` renders no links or Matomo/sponsor URLs | 5.rename.1 |
| `web/packages/web-runtime/tests/unit/components/SidebarNav/__snapshots__/SidebarNav.spec.ts.snap` | Update SidebarNav snapshot with `<nomidocloud-source-offer-stub>` | 5.rename.1 |
| `web/packages/web-runtime/tests/unit/components/Topbar/FeedbackLink.spec.ts` | Assert `FeedbackLink` renders nothing without `href` | 5.rename.1 |
| `web/packages/web-runtime/tests/unit/components/Topbar/__snapshots__/UserMenu.spec.ts.snap` | Update snapshots for `NomidocloudSourceOffer` AGPL-3.0 §13 link | 5.rename.1 |
| `web/packages/web-runtime/tests/unit/composables/layout/useLayout.spec.ts` | Stub `useNomidocloudEntitlementStore` in `useLayout` unit tests | 6.hub.1 |
| `web/vite.config.ts` | Default HTML `TITLE` fallback to `Nomidocloud File`; define `__NOMIDOCLOUD_WEB_BUILD_ID__` and emit `dist/.build-id` | 5.rename.1, 13.web.1 |
| `ios/OpenCloud Action Extension/InfoPlist.xcstrings` | Localize Action Extension display strings for `Nomidocloud File` | 5.rename.1 |
| `ios/OpenCloud File Provider/Info.plist` | Remove `NSExtensionFileProviderDocumentGroup` and set `NSExtensionPrincipalClass` to `NomidocloudReplicatedFileProviderExtension` | 8.ios.1 |
| `ios/OpenCloud Share Extension/InfoPlist.xcstrings` | Localize Share Extension display strings for `Nomidocloud File` | 5.rename.1 |
| `ios/OpenCloud Share Extension/en.lproj/Info.plist` | Set English Share Extension `CFBundleDisplayName` to `Share to Nomidocloud File` | 5.rename.1 |
| `ios/OpenCloud.xcodeproj/project.pbxproj` | Set `APP_PRODUCT_NAME`, `INFOPLIST_KEY_CFBundleDisplayName` to `Nomidocloud File` and bundle IDs to `fr.volandd.nomidocloud.file`; register Hub SSO, entitlement, LAN discovery, plaintext consent, connection mode, and replicated File Provider Swift & test files | 5.rename.1, 6.hub.1, 7.deploy.1, 8.ios.1 |
| `ios/OpenCloud.xcodeproj/xcshareddata/xcschemes/OpenCloudScreenshotsTests.xcscheme` | Update pre-action simulator uninstall bundle ID to `fr.volandd.nomidocloud.file` | 5.rename.1 |
| `ios/OpenCloud/AppDelegate.swift` | Handle `nomidocloud-file://hub-callback` deep-link URL fallback | 6.hub.1 |
| `ios/OpenCloud/Bookmarks/Setup/Steps/BookmarkSetupStepEnterURLViewController.swift` | Add `Sign in with Nomidocloud Hub` CTA alongside server URL entry | 6.hub.1 |
| `ios/OpenCloud/Client/Actions/Actions+Extensions/AvailableOfflineAction.swift` | Sync available-offline pin toggles to `NomidocloudOfflinePolicyBridge` and signal File Provider working set | 8.ios.1 |
| `ios/OpenCloud/Client/Actions/Actions+Extensions/CreateDocumentAction.swift` | Gate document creation on entitlement write-lock | 6.hub.1 |
| `ios/OpenCloud/Client/Actions/Actions+Extensions/ImportPasteboardAction.swift` | Gate pasteboard import on entitlement write-lock | 6.hub.1 |
| `ios/OpenCloud/Client/Actions/Actions+Extensions/UploadBaseAction.swift` | Gate upload action on entitlement write-lock | 6.hub.1 |
| `ios/OpenCloud/Client/Actions/Scanner/ScanAction.swift` | Gate document scan upload on entitlement write-lock | 6.hub.1 |
| `ios/OpenCloud/Client/HelpAndSupportViewController.swift` | Remove hardcoded GitHub issue/discussion links and gate Help button on `VendorServices.shared.helpURL` | 5.rename.1 |
| `ios/OpenCloud/FileProvider Integration/FileProviderInterfaceManager.swift` | Use replicated `NSFileProviderDomain(identifier:displayName:)` initializer and add working-set signaling helpers | 8.ios.1 |
| `ios/OpenCloud/Licensing/Offers/LicenseOfferView.swift` | Replace hardcoded `opencloud.eu` VPP link with `VendorServices.shared.documentationURL` | 5.rename.1 |
| `ios/OpenCloud/OpenCloud.entitlements` | Preserve `group.eu.opencloud.ios` app-group and keychain-access-group across bundle ID change | 5.rename.1 |
| `ios/OpenCloud/Resources/Assets.xcassets/AppIcon.appiconset/branding-icon-1024x1024.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Assets.xcassets/AppIcon.appiconset/branding-icon-120x120.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Assets.xcassets/AppIcon.appiconset/branding-icon-152x152.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Assets.xcassets/AppIcon.appiconset/branding-icon-167x167.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Assets.xcassets/AppIcon.appiconset/branding-icon-180x180.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Assets.xcassets/AppIcon.appiconset/branding-icon-20x20.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Assets.xcassets/AppIcon.appiconset/branding-icon-29x29.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Assets.xcassets/AppIcon.appiconset/branding-icon-40x40.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Assets.xcassets/AppIcon.appiconset/branding-icon-58x58.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Assets.xcassets/AppIcon.appiconset/branding-icon-60x60.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Assets.xcassets/AppIcon.appiconset/branding-icon-76x76.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Assets.xcassets/AppIcon.appiconset/branding-icon-80x80.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Assets.xcassets/AppIcon.appiconset/branding-icon-87x87.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Info.plist` | Use `$(APP_PRODUCT_NAME)` for `CFBundleDisplayName`, preserve `group.eu.opencloud.ios` identifiers and `opencloud`/`oc` schemes, and register `nomidocloud-file` URL scheme | 5.rename.1, 6.hub.1 |
| `ios/OpenCloud/Resources/Theming/eu.opencloud.ios/branding-icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Theming/eu.opencloud.ios/branding-logo.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Theming/eu.opencloud.ios/branding-sidebar-link-icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Theming/eu.opencloud.ios/branding-splashscreen-logo-transparent-UNUSED.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/Resources/Theming/eu.opencloud.ios/branding-splashscreen-logo.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `ios/OpenCloud/SceneDelegate.swift` | Route `nomidocloud-file://hub-callback` URLs in scene openURLContexts | 6.hub.1 |
| `ios/OpenCloud/Tasks/ScheduledTaskManager.swift` | Signal File Provider working set for all domains during `handleBackgroundRefresh(task:)` | 8.ios.1 |
| `ios/OpenCloudAppFramework/Branding/Branding.m` | Set fallback `appDisplayName` to `Nomidocloud File` | 5.rename.1 |
| `ios/OpenCloudAppShared/Branding/Branding+App.swift` | Clear `documentationURL`, `helpURL`, `privacyURL`, and `termsOfUseURL` defaults | 5.rename.1 |
| `ios/OpenCloudAppShared/Client/Actions/Implementations/CreateFolderAction.swift` | Gate folder creation on entitlement write-lock | 6.hub.1 |
| `ios/OpenCloudAppShared/Client/View Controllers/ClientItemViewController.swift` | Refresh entitlement store and display `NomidocloudEntitlementBannerViewController` | 6.hub.1 |
| `ios/OpenCloudAppShared/Tools/VendorServices.swift` | Clear `appStoreLink` and set `recommendToFriendEnabled` default to `false` | 5.rename.1 |
| `android/opencloudApp/build.gradle` | `getGitOriginRemote()` returns "" when no origin push remote exists; set `applicationId` to `fr.volandd.nomidocloud.file`, QA resources, and `NomidocloudFile` APK name | 3.repo.4, 5.rename.1 |
| `android/opencloudApp/src/main/AndroidManifest.xml` | Add `nomidocloud-file://hub-callback` intent-filter to `LoginActivity` while preserving `oc` and `opencloud` schemes; register unexported `NomidocloudLocalExplorerActivity` (`exported="false"`) | 6.hub.1, 9.android.1 |
| `android/opencloudApp/src/main/icon-playstore.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `android/opencloudApp/src/main/java/eu/opencloud/android/dependecyinjection/RemoteDataSourceModule.kt` | Provide `NomidocloudHubClient` in Koin DI module | 6.hub.1 |
| `android/opencloudApp/src/main/java/eu/opencloud/android/dependecyinjection/RepositoryModule.kt` | Bind `NomidocloudHubAuthRepository`, `NomidocloudEntitlementRepository`, `NomidocloudLocalFileRepository`, `NomidocloudArchiveOperations`, `NomidocloudRemoteMountRepository`, and local file use cases | 6.hub.1, 9.android.1 |
| `android/opencloudApp/src/main/java/eu/opencloud/android/dependecyinjection/ViewModelModule.kt` | Register `NomidocloudEntitlementViewModel` (with persistence store) and `NomidocloudLocalExplorerViewModel` in Koin DI module | 6.hub.1, 9.android.1 |
| `android/opencloudApp/src/main/java/eu/opencloud/android/presentation/authentication/LoginActivity.kt` | Handle `nomidocloud-file://hub-callback` intent and add Hub SSO login action | 6.hub.1 |
| `android/opencloudApp/src/main/java/eu/opencloud/android/presentation/documentsprovider/DocumentsStorageProvider.kt` | Expose local `nomidocloud_local:*` root/documents via `NomidocloudLocalDocumentsBridge` and enforce entitlement write-lock on remote write operations via `NomidocloudProviderWriteGuard` | 9.android.1 |
| `android/opencloudApp/src/main/java/eu/opencloud/android/presentation/files/filelist/MainFileListFragment.kt` | Guard FAB and upload triggers when entitlement write-lock is active | 6.hub.1 |
| `android/opencloudApp/src/main/java/eu/opencloud/android/presentation/settings/SettingsFragment.kt` | Update clipboard label to `Nomidocloud File app version` | 5.rename.1 |
| `android/opencloudApp/src/main/java/eu/opencloud/android/ui/activity/DrawerActivity.kt` | Launch `NomidocloudLocalExplorerActivity` from `R.id.nav_local_explorer` drawer item and set accessibility content description | 9.android.1 |
| `android/opencloudApp/src/main/java/eu/opencloud/android/ui/activity/FileDisplayActivity.kt` | Refresh entitlement status and toggle `nomidocloud_entitlement_banner` visibility | 6.hub.1 |
| `android/opencloudApp/src/main/res/drawable-anydpi/notification_icon.xml` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `android/opencloudApp/src/main/res/drawable-hdpi/drawer_logo.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `android/opencloudApp/src/main/res/drawable-hdpi/logo.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `android/opencloudApp/src/main/res/drawable-hdpi/notification_icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `android/opencloudApp/src/main/res/drawable-hdpi/splash_image.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `android/opencloudApp/src/main/res/drawable-mdpi/notification_icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `android/opencloudApp/src/main/res/drawable-xhdpi/notification_icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `android/opencloudApp/src/main/res/drawable-xxhdpi/notification_icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `android/opencloudApp/src/main/res/drawable/icon_background.xml` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `android/opencloudApp/src/main/res/drawable/icon_foreground.xml` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `android/opencloudApp/src/main/res/layout/nav_coordinator_layout.xml` | Add `nomidocloud_entitlement_banner` read-only banner container | 6.hub.1 |
| `android/opencloudApp/src/main/res/menu/drawer_menu.xml` | Add `nav_local_explorer` (`Local Files`) navigation drawer menu item | 9.android.1 |
| `android/opencloudApp/src/main/res/mipmap-anydpi-v26/icon.xml` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 34.brand.1 |
| `android/opencloudApp/src/main/res/values/setup.xml` | Rebrand `app_name`, authorities, root folder, user agent; disable upstream help/privacy/recommend/feedback/rate-me links; preserve DB/OAuth IDs | 5.rename.1 |
| `android/opencloudApp/src/main/res/values/strings.xml` | Rebrand logging summary, multi-account welcome copy, and release notes title to `Nomidocloud File`; add local file explorer and SMB/SFTP mount UI strings | 5.rename.1, 9.android.1 |
| `desktop/CMakeLists.txt` | Set `WITH_UPDATE_NOTIFICATION` default option to `OFF` | 5.rename.1 |
| `desktop/OPENCLOUD.cmake` | Set `APPLICATION_NAME` to `Nomidocloud File`, `APPLICATION_VENDOR` to `Nomidocloud`, `APPLICATION_REV_DOMAIN` to `fr.volandd.nomidocloud.file`; preserve shortname/executable/icon | 5.rename.1 |
| `desktop/opencloud.metainfo.xml.in` | Rebrand AppStream metadata to `Nomidocloud File` / `fr.volandd.nomidocloud` and remove upstream URLs/screenshots/releases | 5.rename.1 |
| `desktop/src/gui/CMakeLists.txt` | Register `NomidocloudEntitlementBanner.qml` in GUI QML resources | 6.hub.1 |
| `desktop/src/gui/MacOSXBundleInfo.plist` | Prepend `(C) 2026 Nomidocloud` to `NSHumanReadableCopyright` and register `nomidocloud-file` URL scheme | 5.rename.1, 6.hub.1 |
| `desktop/src/gui/fetchserversettings.cpp` | Trigger `NomidocloudEntitlement::fetchStatus` in `runAsyncUpdates()` | 6.hub.1 |
| `desktop/src/gui/qml/FolderDelegate.qml` | Mount `NomidocloudEntitlementBanner` in folder delegate | 6.hub.1 |
| `desktop/src/libsync/CMakeLists.txt` | Compile `nomidocloudhubsso.{h,cpp}`, `nomidocloudentitlement.{h,cpp}`, and `nomidocloudconnectionmode.cpp` in `libsync` | 6.hub.1, 7.deploy.1 |
| `desktop/src/libsync/account.cpp` | Implement `entitlementStatus()`, `setEntitlementStatus()`, and `isEntitlementWriteLocked()` on `Account` | 6.hub.1 |
| `desktop/src/libsync/account.h` | Declare `entitlementWriteLocked` property and entitlement status accessors on `Account` | 6.hub.1 |
| `desktop/src/libsync/discovery.cpp` | Block `SyncFileItem::Up` writes during discovery when entitlement write-lock is active | 6.hub.1 |
| `desktop/src/libsync/opencloudtheme.cpp` | Override `helpUrl()` to empty `QUrl{}` and `about()` with `Nomidocloud File` GPL-2.0 notice | 5.rename.1 |
| `desktop/src/libsync/opencloudtheme.h` | Declare `helpUrl()` and `about()` overrides on `OpenCloudTheme` | 5.rename.1 |
| `desktop/src/libsync/owncloudpropagator.cpp` | Abort `SyncFileItem::Up` jobs with `PropagateIgnoreJob` when entitlement write-lock is active while preserving `Down` downloads | 6.hub.1 |
| `desktop/src/resources/theme/colored/1024-opencloud-icon-sidebar.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/1024-opencloud-icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/128-opencloud-icon-sidebar.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/128-opencloud-icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/150-opencloud-icon-ms.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/16-opencloud-icon-sidebar.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/16-opencloud-icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/24-opencloud-icon-sidebar.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/24-opencloud-icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/256-opencloud-icon-sidebar.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/256-opencloud-icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/310-opencloud-icon-ms.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/32-opencloud-icon-sidebar.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/32-opencloud-icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/44-opencloud-icon-ms.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/48-opencloud-icon-sidebar.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/48-opencloud-icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/512-opencloud-icon-sidebar.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/512-opencloud-icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/64-opencloud-icon-sidebar.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/colored/64-opencloud-icon.png` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/dark-systray/ocl-ui_error-flieder-colour.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/dark-systray/ocl-ui_info-flieder-colour.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/dark-systray/ocl-ui_logo-flieder.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/dark-systray/ocl-ui_offline-flieder-colour.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/dark-systray/ocl-ui_pause-flieder-colour.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/dark-systray/ocl-ui_sync-flieder-colour.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/light-systray/ocl-ui_error-petrol-colour.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/light-systray/ocl-ui_info-petrol-colour.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/light-systray/ocl-ui_logo-petrol.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/light-systray/ocl-ui_offline-petrol-colour.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/light-systray/ocl-ui_pause-petrol-colour.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/light-systray/ocl-ui_sync-petrol-colour.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/mask-systray/ocl-ui_error-hex#000.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/mask-systray/ocl-ui_info-hex#000.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/mask-systray/ocl-ui_logo-hex#000.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/mask-systray/ocl-ui_offline-hex#000.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/mask-systray/ocl-ui_pause-hex#000.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/mask-systray/ocl-ui_sync-hex#000.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/universal/opencloud-icon-sidebar.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/universal/opencloud-icon.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/src/resources/theme/universal/wizard_logo.svg` | Replace artwork with the F-13 C-1 Nomidocloud File mark | 33.brand.1 |
| `desktop/test/CMakeLists.txt` | Register `testnomidocloudhubsso`, `testnomidocloudentitlement`, and `testnomidocloudconnectionmode` Qt test targets | 6.hub.1, 7.deploy.1 |
