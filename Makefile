.DEFAULT_GOAL := help
.PHONY: help install hooks-install hooks-check generate format lint typecheck test build check check-all

help:
	@echo 'install | hooks-install | hooks-check | generate | format | lint | typecheck | check | test | build | check-all'

install:
	uv sync --locked
	go mod download

hooks-install:
	uv run --locked pre-commit install

hooks-check:
	uv run --locked pre-commit run --all-files --show-diff-on-failure

generate:
	uv run --locked python codegen/generate.py

format:
	git ls-files -z --cached --others --exclude-standard -- '*.md' ':!:contract/semantics/**' | xargs -0 uv run --locked mdformat --number
	gofmt -w *.go internal/jsonunion/*.go internal/opt/*.go internal/wire/*.go internal/wire/sessionstream/*.go scripts/acceptance/*.go webhooks/*.go
	uv run --locked ruff check --fix .
	uv run --locked ruff format .

lint:
	git ls-files -z --cached --others --exclude-standard -- '*.md' ':!:contract/semantics/**' | xargs -0 uv run --locked mdformat --check --number
	@test -z "$$(gofmt -l *.go internal/jsonunion/*.go internal/opt/*.go internal/wire/*.go internal/wire/sessionstream/*.go scripts/acceptance/*.go webhooks/*.go)" || { gofmt -l *.go internal/jsonunion/*.go internal/opt/*.go internal/wire/*.go internal/wire/sessionstream/*.go scripts/acceptance/*.go webhooks/*.go; exit 1; }
	go vet ./...
	uv run --locked ruff check --no-fix .
	uv run --locked ruff format --check .

typecheck:
	uv run --locked pyright

test:
	go test -race ./...
	uv run --locked python -m pytest
	uv run --locked python scripts/accept-installed.py --offline

build:
	go build ./...

check: lint typecheck

check-all: install check test build
