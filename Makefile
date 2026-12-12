.PHONY: build install install-skill uninstall-skill test clean

build:
	go build -o relay ./cmd/relay

install: build
	@test -n "$(HOME)" || { echo "HOME is not set" >&2; exit 1; }
	@dest_dir="$(HOME)/.local/bin"; \
	mkdir -p "$$dest_dir"; \
	tmp="$$dest_dir/.relay.tmp.$$$$"; \
	cp relay "$$tmp" && chmod 0755 "$$tmp" && mv -f "$$tmp" "$$dest_dir/relay" || { rm -f "$$tmp"; exit 1; }

install-skill:
	@SRC="$(CURDIR)/skill"; \
	linked=0; \
	failed=0; \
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
		mkdir -p "$$dir" || { failed=1; continue; }; \
		target="$$dir/relay"; \
		if [ -L "$$target" ]; then \
			cur="$$(readlink "$$target")"; \
			if [ "$$cur" != "$$SRC" ]; then \
				echo "skipped: $$target (points to $$cur, not $$SRC)"; \
				continue; \
			fi; \
		elif [ -e "$$target" ]; then \
			echo "skipped: $$target (already exists and is not a symlink)"; \
			continue; \
		fi; \
		if ln -sfn "$$SRC" "$$target"; then \
			echo "linked: $$target -> $$SRC"; \
			linked=$$((linked + 1)); \
		else \
			failed=1; \
		fi; \
	done; \
	if [ "$$linked" -eq 0 ] && [ "$$failed" -eq 0 ]; then \
		echo "no supported agent config directories found; symlink $$SRC manually into your skills dir"; \
	fi; \
	exit "$$failed"

uninstall-skill:
	@SRC="$(CURDIR)/skill"; \
	failed=0; \
	for target in \
		"$(HOME)/.pi/agent/skills/relay" \
		"$(HOME)/.claude/skills/relay" \
		"$(HOME)/.codex/skills/relay" \
		"$(HOME)/.gemini/antigravity/skills/relay" \
		"$(HOME)/.config/opencode/skills/relay" \
		"$(HOME)/.agents/skills/relay"; do \
		if [ -L "$$target" ]; then \
			cur="$$(readlink "$$target")"; \
			if [ "$$cur" = "$$SRC" ]; then \
				if rm "$$target"; then \
					echo "removed: $$target"; \
				else \
					failed=1; \
				fi; \
			else \
				echo "skipped: $$target (points to $$cur, not $$SRC)"; \
			fi; \
		fi; \
	done; \
	exit "$$failed"

test:
	go test -race -v ./...

clean:
	rm -f relay
