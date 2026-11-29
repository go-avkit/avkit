module github.com/go-avkit/avkit/tools/fsrbench

go 1.27.4

require (
	github.com/go-avkit/avkit v0.21.0
	github.com/spf13/cobra v1.10.2
)

require (
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/spf13/pflag v1.0.9 // indirect
)

// The tool measures the upscale package of this very tree.
replace github.com/go-avkit/avkit => ../..
