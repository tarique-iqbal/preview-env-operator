# Releasing

How versions are numbered, how a release is cut, what the release workflow publishes, and how to verify what it
published. Back to the [README](../README.md).

- [Versioning](#versioning)
- [What a release contains](#what-a-release-contains)
- [Cutting a release](#cutting-a-release)
- [The release workflow](#the-release-workflow)
- [Dry run](#dry-run)
- [Verifying a release](#verifying-a-release)
- [When a release fails](#when-a-release-fails)
- [Keeping dependencies current](#keeping-dependencies-current)

## Versioning

Releases follow [semantic versioning](https://semver.org/) with tags `vMAJOR.MINOR.PATCH`, for example `v0.1.0`.
Pre-releases carry a suffix, for example `v0.2.0-rc.1`, and are marked as pre-releases on GitHub.

While the major version is `0`, a minor version may contain breaking changes; that matches the API still being
`v1beta1`. Breaking changes are called out in the release notes.

## What a release contains

| Artifact | Where |
|---|---|
| Container image for `linux/amd64` and `linux/arm64` | `ghcr.io/tarique-iqbal/preview-env-operator:vX.Y.Z` |
| SBOM (SPDX) and SLSA provenance | attached to the image in GHCR |
| cosign signature (keyless) | stored next to the image in GHCR |
| `install.yaml`: CRD, RBAC, webhooks, cert-manager resources, the manager Deployment | asset of the GitHub Release |
| Release notes: commits since the previous tag, grouped by type; install and verify commands | the GitHub Release |

- **Only the exact version tag is published**, never `latest` or `vX.Y`. The operator's own webhook warns about
  mutable tags for the same reason: a tag that moves makes deployments non-reproducible.
- **`install.yaml` references the image by digest** (`…@sha256:…`), so it always deploys exactly the image that was
  tested and signed, even if the tag were pushed again.
- `install.yaml` isn't committed to the repository; it's built for each release.

Install a release:

```sh
kubectl apply -f https://github.com/tarique-iqbal/preview-env-operator/releases/download/v0.1.0/install.yaml
# or the newest non-pre-release:
kubectl apply -f https://github.com/tarique-iqbal/preview-env-operator/releases/latest/download/install.yaml
```

## Cutting a release

1. Make sure `main` is green in CI and contains everything for the release.
2. Optionally start a [dry run](#dry-run) from the Actions tab.
3. Tag the commit and push the tag:

   ```sh
   git switch main && git pull
   git tag -a v0.1.0 -m "v0.1.0"
   git push origin v0.1.0
   ```

4. Watch the **Release** workflow in the Actions tab. It takes about 15 minutes, most of it the end-to-end test.
5. Check the release page: notes, `install.yaml`, and the image in the repository's Packages.

The GHCR package is public, so clusters pull the image without credentials. If a pull ever asks for credentials,
check the visibility under the package's settings (Package settings → Change visibility).

## The release workflow

`.github/workflows/release.yml` runs on every pushed tag starting with `v`:

```
prepare ──► lint ──┐
        └─► test ──┴─► e2e ──► image ──► release
```

| Job | What it does |
|---|---|
| `prepare` | checks that the tag is a semantic version and points to a commit on `main`; otherwise the release stops here |
| `lint`, `test`, `e2e` | the same reusable workflows as CI, on the tagged commit: what ships passed the same checks as `main` |
| `image` | builds both platforms with Buildx (the Dockerfile cross-compiles, so no emulation), embeds the version and commit, pushes the image with SBOM and provenance, signs the digest with cosign |
| `release` | builds `install.yaml` with the image digest, writes the notes with `hack/release-notes.sh`, creates the GitHub Release |

Each job has only the permissions it needs: `packages: write` and `id-token: write` (for keyless signing) in
`image`, `contents: write` in `release`, read-only elsewhere. No secrets are configured; everything uses the
workflow's `GITHUB_TOKEN` and OIDC identity.

Releases of the same tag never run in parallel and are never cancelled halfway.

The manager logs its version and commit at startup:

```
INFO  setup  Starting manager  {"version": "v0.1.0", "commit": "1a2b3c4d…"}
```

## Dry run

Starting the **Release** workflow by hand (Actions → Release → Run workflow) runs everything except publishing:

- lint, tests and end-to-end test;
- the image for both platforms, with SBOM and provenance, but not pushed or signed;
- `install.yaml` and the release notes, uploaded as the workflow artifact `release-dry-run`.

The version is `v0.0.0-dryrun.<commit>`. Use it to test changes to the release workflow, or before the first real
release.

To build the multi-arch image locally without pushing:

```sh
docker buildx build --platform linux/amd64,linux/arm64 \
  --build-arg VERSION=v0.0.0-local --output type=local,dest=/tmp/manager .
file /tmp/manager/linux_*/manager
```

## Verifying a release

**Signature:** the image is signed by the release workflow of this repository, at a tag:

```sh
cosign verify ghcr.io/tarique-iqbal/preview-env-operator:v0.1.0 \
  --certificate-identity-regexp '^https://github.com/tarique-iqbal/preview-env-operator/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

**Platforms, SBOM and provenance:**

```sh
docker buildx imagetools inspect ghcr.io/tarique-iqbal/preview-env-operator:v0.1.0
docker buildx imagetools inspect ghcr.io/tarique-iqbal/preview-env-operator:v0.1.0 --format '{{ json .SBOM }}'
docker buildx imagetools inspect ghcr.io/tarique-iqbal/preview-env-operator:v0.1.0 --format '{{ json .Provenance }}'
```

**The installer pins the digest:**

```sh
curl -sL https://github.com/tarique-iqbal/preview-env-operator/releases/download/v0.1.0/install.yaml | grep image:
```

## When a release fails

- **`prepare` fails:** the tag isn't `vX.Y.Z[-suffix]`, or its commit isn't on `main`. Delete the tag
  (`git push --delete origin vX.Y.Z && git tag -d vX.Y.Z`), fix, tag again.
- **`lint`, `test` or `e2e` fails:** nothing was published. Fix on `main`, delete the tag, and tag the new commit.
  Don't re-tag a different commit with a version that was already published.
- **`image` fails after pushing, or `release` fails:** the image may already be in GHCR. Re-run the failed jobs from
  the Actions tab; the build is reproducible, and `gh release create` refuses to create the same release twice.
- **A bad release is out:** don't move the tag. Publish a new patch version with the fix; mark the bad release as
  such in its notes.

## Keeping dependencies current

- **Vulnerabilities:** `make vulncheck` runs `govulncheck` in the lint job on every push and pull request, and
  weekly on a schedule (`.github/workflows/govulncheck.yml`), because new vulnerabilities are published without
  any code change. It reports only vulnerabilities in code the operator actually calls. Fix a finding by bumping the
  module, or the `toolchain` line in `go.mod` for the standard library.
- **Dependabot** (`.github/dependabot.yml`) opens monthly pull requests for the GitHub Actions (keeping the commit-SHA
  pins current) and for Go modules, with the Kubernetes libraries and controller-runtime grouped together.
  `sigs.k8s.io/gateway-api` is held at v1.6.x, because v1.7 requires Go 1.27.
- **The Dockerfile's base images** (`golang:1.26`, `distroless/static:nonroot`) are floating tags, so each build
  picks up their latest patches.
