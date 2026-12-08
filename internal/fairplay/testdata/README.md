# FairPlay golden vector

`track_1720704575_s1.{json,ct,pt}` is Temari's public test track 1720704575_s1:
the legacy key template (`.json`), one encrypted sample (`.ct`) and its plaintext
(`.pt`), decoded from the embedded copies in [Temari](https://github.com/SyngUp/Temari)'s
`bindings/go/temari_test.go` at v0.5.1 (MIT License; also preserved in
[`amcore-go/fairplay/doc.go`](https://github.com/AMDL-Web/amcore-go/blob/main/fairplay/doc.go)).

**Shared fixture, do not move or rename.** These files are read by relative path from:

- `tools/temaridiff` (a separate Go module that diff-tests `internal/fairplay` against
  upstream Temari: `diff_test.go` and `bench_test.go`, via
  `../../internal/fairplay/testdata/`)

## License

```text
MIT License

Copyright (c) 2025 Temari contributors

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```
