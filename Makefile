COMPOSE_CHAOS := docker compose -f docker-compose.yml -f docker-compose.chaos.yml

.PHONY: up-chaos down-chaos

up-chaos:
	$(COMPOSE_CHAOS) up -d --build

down-chaos:
	$(COMPOSE_CHAOS) down
