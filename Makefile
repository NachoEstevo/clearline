.PHONY: up down build vet test lab seed audit api worker

up:
	docker compose up -d --wait

down:
	docker compose down

build:
	go build ./...

vet:
	go vet ./...

test:
	go test -race ./...

lab:
	go run ./cmd/lab list

seed:
	go run ./cmd/lab seed

audit:
	go run ./cmd/lab invariant-audit

api:
	go run ./cmd/issuer api

worker:
	go run ./cmd/issuer worker
