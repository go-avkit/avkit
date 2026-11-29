module github.com/go-avkit/avkit/upscale/gpu

go 1.27.4

require (
	github.com/go-avkit/avkit v0.0.0
	github.com/go-gfx/vulkan v0.3.0
	github.com/go-gfx/wgsl v0.9.0
	github.com/go-macos/metal v0.8.0
)

require (
	github.com/ebitengine/purego v0.11.3 // indirect
	github.com/go-macos/objc v0.12.0 // indirect
)

replace github.com/go-avkit/avkit => ../..
