.PHONY: setup build test check format cross-build npm-pack docker

setup:
	git --git-dir=.git config core.hooksPath .githooks

build:
	go build -trimpath -o seol ./cmd/seol

test:
	go test -race ./...

check: setup
	.githooks/pre-commit --all
	@unformatted="$$(gofmt -l .)" || exit 1; \
	test -z "$$unformatted" || { echo "Run 'make format' to format:" >&2; echo "$$unformatted" >&2; exit 1; }
	go run ./scripts/commentlint
	./scripts/deadcode.sh
	go vet ./...
	go test -race ./...
	npm test
	npm pack --dry-run

format:
	gofmt -w .

cross-build:
	./scripts/build-all.sh

npm-pack:
	npm pack --dry-run

docker:
	docker build -t seol:dev .
