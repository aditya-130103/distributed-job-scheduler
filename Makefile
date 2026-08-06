.PHONY: up down restart logs frontend clean help

## Start the full backend stack (postgres, redis, api, worker, notifier)
up:
	@if [ ! -f .env ]; then \
		echo "No .env found — copying from .env.example"; \
		cp .env.example .env; \
	fi
	docker compose up --build

## Stop all services
down:
	docker compose down

## Restart all services
restart: down up

## Follow logs for all services
logs:
	docker compose logs -f

## Run the Next.js frontend in dev mode (hot reload — for active frontend development only)
## Not needed if you already ran `make up` — the frontend runs as a container
frontend:
	cd frontend/dashboard && npm install && npm run dev

## Stop all services and wipe volumes (resets DB and Redis)
clean:
	docker compose down --volumes --remove-orphans

## Show available commands
help:
	@echo ""
	@echo "Available commands:"
	@echo "  make up        — start full backend stack"
	@echo "  make down      — stop all services"
	@echo "  make restart   — stop and restart all services"
	@echo "  make logs      — follow logs for all services"
	@echo "  make frontend  — run Next.js dev server on :3000"
	@echo "  make clean     — stop all services and wipe volumes"
	@echo ""
