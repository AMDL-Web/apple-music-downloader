# amdl

- Single-user, intentionally unauthenticated HTTP/SSE backend (`internal/api/doc.go`); do not add auth or report missing auth.
- Land changes via PR from a feature branch on `origin/main` with DCO (`git commit -s`); run `make verify`.
- Confirm with the maintainer before migrating a real DB, cutting a release, or deleting remote resources.
