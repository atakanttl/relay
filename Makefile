.PHONY: build install install-skill test clean

build:
	go build -o relay ./cmd/relay

install: build
	mkdir -p $(HOME)/.local/bin
	rm -f $(HOME)/.local/bin/relay
	cp relay $(HOME)/.local/bin/relay

install-skill:
	@SRC="$(CURDIR)/skill"; \
	for dir in \
		"$(HOME)/.agents/skills" \
		"$(HOME)/.pi/agent/skills" \
		"$(HOME)/.claude/skills" \
		"$(HOME)/.codex/skills" \
		"$(HOME)/.gemini/antigravity/skills" \
		"$(HOME)/.config/opencode/skills"; do \
		mkdir -p "$$dir"; \
		ln -sfn "$$SRC" "$$dir/relay"; \
		echo "linked: $$dir/relay -> $$SRC"; \
	done

test:
	go test -v ./...

clean:
	rm -f relay
