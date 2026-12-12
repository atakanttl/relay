.PHONY: build install test clean

build:
	go build -o relay ./cmd/relay

install: build
	mkdir -p $(HOME)/.local/bin
	rm -f $(HOME)/.local/bin/relay
	cp relay $(HOME)/.local/bin/relay

test:
	go test ./...

clean:
	rm -f relay
