.PHONY: up down build vet test lab api worker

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

api:
	go run ./cmd/issuer api

worker:
	go run ./cmd/issuer worker
