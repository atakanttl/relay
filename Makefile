.PHONY: build install install-skill uninstall-skill test clean

build:
	go build -o relay ./cmd/relay

install: build
	mkdir -p $(HOME)/.local/bin
	rm -f $(HOME)/.local/bin/relay
	cp relay $(HOME)/.local/bin/relay

install-skill:
	@SRC="$(CURDIR)/skill"; \
	linked=0; \
	for pair in \
		"$(HOME)/.pi/agent:$(HOME)/.pi/agent/skills" \
		"$(HOME)/.claude:$(HOME)/.claude/skills" \
		"$(HOME)/.codex:$(HOME)/.codex/skills" \
		"$(HOME)/.gemini/antigravity:$(HOME)/.gemini/antigravity/skills" \
		"$(HOME)/.config/opencode:$(HOME)/.config/opencode/skills" \
		"$(HOME)/.agents:$(HOME)/.agents/skills"; do \
		parent="$${pair%%:*}"; \
		dir="$${pair#*:}"; \
		[ -d "$$parent" ] || continue; \
		mkdir -p "$$dir"; \
		target="$$dir/relay"; \
		if [ -e "$$target" ] && [ ! -L "$$target" ]; then \
			echo "skipped: $$target (already exists and is not a symlink)"; \
			continue; \
		fi; \
		ln -sfn "$$SRC" "$$target"; \
		echo "linked: $$target -> $$SRC"; \
		linked=$$((linked + 1)); \
	done; \
	if [ "$$linked" -eq 0 ]; then \
		echo "no supported agent config directories found; symlink $$SRC manually into your skills dir"; \
	fi

uninstall-skill:
	@for target in \
		"$(HOME)/.pi/agent/skills/relay" \
		"$(HOME)/.claude/skills/relay" \
		"$(HOME)/.codex/skills/relay" \
		"$(HOME)/.gemini/antigravity/skills/relay" \
		"$(HOME)/.config/opencode/skills/relay" \
		"$(HOME)/.agents/skills/relay"; do \
		if [ -L "$$target" ]; then \
			rm "$$target"; \
			echo "removed: $$target"; \
		fi; \
	done

test:
	go test -v ./...

clean:
	rm -f relay
