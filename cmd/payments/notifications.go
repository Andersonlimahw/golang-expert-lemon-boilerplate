package main

import (
	"fmt"

	notificationmessaging "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/adapters/messaging"
	notificationpostgres "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/adapters/postgres"
	notificationapplication "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/application"
	notificationweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/web"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/messaging"
	sharedweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/web"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

type notificationsModule struct {
	handlers  *notificationweb.Handlers
	projector notificationpostgres.Projector
	consumer  *messaging.Consumer
}

func newNotificationsModule(pool *pgxpool.Pool, verifier sharedweb.TokenVerifier, store *eventstore.Store) (*notificationsModule, error) {
	if pool == nil || store == nil {
		return nil, fmt.Errorf("notifications: database and event store are required")
	}
	queries := notificationpostgres.NewQueries(pool)
	list := notificationapplication.NewListNotifications(queries)
	consumer, err := notificationmessaging.NewConsumer(pool, store)
	if err != nil {
		return nil, err
	}
	return &notificationsModule{
		handlers:  notificationweb.NewHandlers(verifier, list),
		projector: notificationpostgres.Projector{},
		consumer:  consumer,
	}, nil
}

func (m *notificationsModule) Mount(router gin.IRouter) { m.handlers.Mount(router) }
