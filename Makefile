.PHONY: verify-host test report-check

verify-host:
	./verify/verify-host.sh

test:
	go -C spikes test ./...
	go -C verify test ./...

report-check:
	go -C verify run ./cmd/reportcheck ../verify/reports
