# Nomidocloud File — Public Source

This repository publishes the corresponding source code for released versions of
**Nomidocloud File**. Each release tag (`vX.Y.Z`) creates one commit containing the
exact source tree used to build the published server image, published automatically
by the release workflow.

Nomidocloud is not affiliated with OpenCloud GmbH.

## Upstream origin and modifications

Nomidocloud File is derived from the OpenCloud project:

- `server/` — [opencloud-eu/opencloud](https://github.com/opencloud-eu/opencloud) tag `v9.2.0` (`8b4139136232a5feac39c24be9a7a03d46c67bfc`)
- `web/` — [opencloud-eu/web](https://github.com/opencloud-eu/web) tag `v8.3.0` (`ce856ac246eaafb63fe2d7d78402168d668f3376`)

See [UPSTREAM.md](UPSTREAM.md) for the full list of upstream commits, stripped paths,
and Nomidocloud modifications.

## Build from source

Build the server container image from the repository root with Docker. No account
or access token is needed:

```sh
docker build -f deploy/nas/Dockerfile --build-arg WEB_BUILD_ID=local -t nomido-file-server .
```

## Licences

- `server/` — Apache-2.0 (see [`server/LICENSE`](server/LICENSE))
- `web/` — AGPL-3.0 (see [`web/LICENSE`](web/LICENSE))
- `deploy/nas/` — AGPL-3.0 (see [`LICENSE`](LICENSE))
