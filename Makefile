.PHONY: verify-host test report-check server web archcheck

verify-host:
	./verify/verify-host.sh

test:
	go -C spikes test ./...
	go -C spikes test github.com/ihsieh31/alca-bots/verify/...
	go -C spikes test github.com/ihsieh31/alca-bots/server/...

report-check:
	go -C verify run ./cmd/reportcheck ../verify/reports

server:
	@set -e; built=0; \
	for cmd in alca-helper alcad; do \
		if [ -d "server/cmd/$$cmd" ]; then \
			mkdir -p server/bin; \
			go -C spikes build -o "$(CURDIR)/server/bin/$$cmd" "github.com/ihsieh31/alca-bots/server/cmd/$$cmd"; \
			built=1; \
		fi; \
	done; \
	if [ "$$built" -eq 0 ]; then \
		echo "server: 等待 T07（alca-helper）與 T38（alcad）建立 server/cmd 後才能建置" >&2; \
		exit 1; \
	fi

web:
	@if [ ! -f web/package.json ]; then \
		echo "web: 等待 T24 建立 web/package.json 後才能建置" >&2; \
		exit 1; \
	fi
	npm --prefix web run build

archcheck:
	@if [ ! -d server/tools/archcheck ]; then \
		echo "archcheck: 等待 T14 建立 server/tools/archcheck 後才能執行" >&2; \
		exit 1; \
	fi
	go -C spikes run github.com/ihsieh31/alca-bots/server/tools/archcheck

.PHONY: bundle-m1
bundle-m1:
	./server/scripts/bundle-m1.sh
