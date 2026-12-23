module github.com/semyonfox/seol

// the exact patch release, so an older Go refuses to build instead of shipping
// known crashes like GO-2026-6859 in MaxBytesReader, which every upload uses
go 1.27.5

require (
	github.com/alecthomas/chroma/v2 v2.27.0
	github.com/f1sherb0y/mermaid-go v0.1.0
	github.com/yuin/goldmark v1.8.8
	golang.org/x/image v0.49.0
	golang.org/x/net v0.65.0
	golang.org/x/sys v0.51.0
	modernc.org/sqlite v1.64.0
)

require (
	github.com/d2lang/elk-go v0.2.0 // indirect
	github.com/dlclark/regexp2/v2 v2.2.1 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.2.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
	// sqlite is only validated against the libc its own go.mod pins, so keep
	// this matched to it instead of letting go get -u move it on its own
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.13.1 // indirect
)
