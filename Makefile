# ServiceMan follows the service-project convention: `build` makes one
# static executable, `install` copies that already built executable to
# ~/.local/bin and the config template to ~/.config/serviceman/ (it never
# builds), `uninstall` removes the executable, `clean` the build.

BIN        := serviceman
PREFIX     ?= $(HOME)/.local
BINDIR     := $(PREFIX)/bin
CONFIG_DIR := $(HOME)/.config/$(BIN)
CONFIG     := $(CONFIG_DIR)/config.json
TEMPLATE   := config.template.json

# Static (no cgo), so the binary runs on any Linux server without Go or a
# matching libc there.
build:
	CGO_ENABLED=0 go build -trimpath -o $(BIN) .

# An existing config is never changed without asking: Update (default; add
# the template's missing fields, nothing is removed or changed), Keep,
# or Replace (after a timestamped backup). Without a terminal it is kept.
# It never builds: run `make build` on the build machine first, so the machine
# that installs needs only make and the binary, not Go.
install:
	@if [ ! -f $(BIN) ]; then \
		echo "no ./$(BIN) to install: run make build on the build machine first" >&2; \
		exit 1; \
	fi
	install -Dm755 $(BIN) $(BINDIR)/$(BIN)
	@echo "installed $(BINDIR)/$(BIN)"
	@set -e; \
	if [ ! -e "$(CONFIG)" ]; then \
		install -Dm644 $(TEMPLATE) "$(CONFIG)"; \
		echo "installed $(CONFIG) from $(TEMPLATE)"; \
	elif [ ! -t 0 ]; then \
		echo "kept the existing $(CONFIG) (no terminal to ask; run make install from a terminal to update or replace it)"; \
	else \
		printf '%s already exists. [U]pdate it with new fields, [k]eep it, or [r]eplace it (a backup is kept)? ' "$(CONFIG)"; \
		read answer; \
		case "$$answer" in \
		k|K) echo "kept $(CONFIG)" ;; \
		r|R) backup="$(CONFIG).$$(date +%Y%m%d-%H%M%S).bak"; \
		     cp -p "$(CONFIG)" "$$backup"; \
		     install -m644 $(TEMPLATE) "$(CONFIG)"; \
		     echo "replaced $(CONFIG) (backup: $$backup)" ;; \
		*)   $(BINDIR)/$(BIN) config update "$(CONFIG)" ;; \
		esac; \
	fi
	@echo "start the ServiceMan daemon with 'serviceman daemon install' (or D in the TUI) if it isn't running"

# Stops the ServiceMan daemon first: its unit runs this executable and would
# otherwise keep failing. The config and log files are left alone.
uninstall:
	@if [ -x $(BINDIR)/$(BIN) ]; then $(BINDIR)/$(BIN) daemon uninstall; fi
	rm -f $(BINDIR)/$(BIN)
	@echo "removed $(BINDIR)/$(BIN); config kept in $(CONFIG_DIR)"

clean:
	rm -f $(BIN)

vet:
	go vet ./...

.PHONY: build install uninstall clean vet
