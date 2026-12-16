# agy (CLI and desktop app) discovers global skills in ~/.gemini/config/skills. It
# resolves symlinks and denies reads outside its allowed roots, so it needs a real
# copy; the marker file records that the copy is ours to refresh or remove.
AGY_SKILL := $(HOME)/.gemini/config/skills/relay
AGY_LEGACY := $(HOME)/.gemini/antigravity/skills/relay
AGY_MARKER := .installed-by-relay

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
	if [ -d "$(HOME)/.gemini" ]; then \
		target="$(AGY_SKILL)"; \
		if [ -L "$$target" ] && [ "$$(readlink "$$target")" = "$$SRC" ]; then rm "$$target"; fi; \
		if [ -L "$$target" ] || { [ -e "$$target" ] && [ ! -f "$$target/$(AGY_MARKER)" ]; }; then \
			echo "skipped: $$target (already exists and was not installed by relay)"; \
		elif mkdir -p "$$target" && cp -R "$$SRC/." "$$target/" && touch "$$target/$(AGY_MARKER)"; then \
			echo "copied: $$SRC -> $$target (re-run make install-skill after editing the skill)"; \
			linked=$$((linked + 1)); \
			if [ -L "$(AGY_LEGACY)" ] && [ "$$(readlink "$(AGY_LEGACY)")" = "$$SRC" ]; then \
				rm "$(AGY_LEGACY)" && echo "removed: $(AGY_LEGACY) (agy does not read this path)"; \
			fi; \
		else \
			failed=1; \
		fi; \
	fi; \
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
	if [ ! -L "$(AGY_SKILL)" ] && [ -f "$(AGY_SKILL)/$(AGY_MARKER)" ]; then \
		if rm -r "$(AGY_SKILL)"; then echo "removed: $(AGY_SKILL)"; else failed=1; fi; \
	fi; \
	exit "$$failed"

test:
	go test -race -v ./...

clean:
	rm -f relay
