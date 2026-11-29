# Go's build cache decides what to rebuild.
.PHONY: build/smooth
build/smooth:
	go build -o $@ .
