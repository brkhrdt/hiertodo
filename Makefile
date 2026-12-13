BIN := todo
PKG := ./cmd/todo
DB ?=
ARGS ?=

ifneq ($(strip $(DB)),)
DB_FLAG := --db $(DB)
else
DB_FLAG :=
endif

.DEFAULT_GOAL := help

.PHONY: help build install run test test-v vet fmt tidy clean demo \
	add list show update done reopen note remove restore

help: ## Show available targets and usage
	@echo "Usage: make <target> [ARGS='...'] [DB=path/to.db]"
	@echo ""
	@echo "Development targets:"
	@grep -E '^[a-zA-Z0-9_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-12s %s\n", $$1, $$2}'
	@echo ""
	@echo "Examples:"
	@echo "  make build"
	@echo "  make test"
	@echo "  make add ARGS='\"Ship v1.0\" --mode list --priority high'"
	@echo "  make list DB=./dev.db"
	@echo "  make run ARGS='show 1'"

build: ## Build the todo binary
	go build -o $(BIN) $(PKG)

install: ## Install todo into GOPATH/bin
	go install $(PKG)

run: ## Run todo with ARGS (e.g. make run ARGS='list')
	go run $(PKG) $(DB_FLAG) $(ARGS)

test: ## Run all unit tests
	go test ./...

test-v: ## Run all unit tests with verbose output
	go test -v ./...

vet: ## Run go vet
	go vet ./...

fmt: ## Format Go source files
	go fmt ./...

tidy: ## Tidy go.mod and go.sum
	go mod tidy

clean: ## Remove built binary
	rm -f $(BIN)

demo: ## Run interactive feature demo
	./demo.sh

add: build ## Add a todo (pass flags/title via ARGS)
	./$(BIN) $(DB_FLAG) add $(ARGS)

list: build ## List todos (pass flags via ARGS)
	./$(BIN) $(DB_FLAG) list $(ARGS)

show: build ## Show a todo by ID (e.g. make show ARGS='1')
	./$(BIN) $(DB_FLAG) show $(ARGS)

update: build ## Update a todo (e.g. make update ARGS='1 --priority high')
	./$(BIN) $(DB_FLAG) update $(ARGS)

done: build ## Mark a todo done (e.g. make done ARGS='1')
	./$(BIN) $(DB_FLAG) done $(ARGS)

reopen: build ## Reopen a todo (e.g. make reopen ARGS='1')
	./$(BIN) $(DB_FLAG) reopen $(ARGS)

note: build ## Append a note to a todo (e.g. make note ARGS='1 "Started work"')
	./$(BIN) $(DB_FLAG) note $(ARGS)

remove: build ## Soft-delete or purge a todo (e.g. make remove ARGS='1')
	./$(BIN) $(DB_FLAG) remove $(ARGS)

restore: build ## Restore a soft-deleted todo (e.g. make restore ARGS='1')
	./$(BIN) $(DB_FLAG) restore $(ARGS)
