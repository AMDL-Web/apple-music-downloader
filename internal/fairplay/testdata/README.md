# FairPlay golden vector

`track_1720704575_s1.{json,ct,pt}` is Temari's public test track 1720704575_s1:
the key template (`.json`), one encrypted sample (`.ct`) and its plaintext
(`.pt`), decoded from the embedded copies in Temari's
`bindings/go/temari_test.go` at v0.5.1 (MIT License; see `../doc.go`).

**Shared fixture, do not move or rename.** These files are read by relative path from:

- `tools/temaridiff` (a separate Go module that diff-tests `internal/fairplay` against
  upstream Temari: `diff_test.go` and `bench_test.go`, via
  `../../internal/fairplay/testdata/`)
