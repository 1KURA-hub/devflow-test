// devflow worker 进程：单独运行 MQ 消费者，不暴露 HTTP。
//
// 与 cmd/server 共享同一份依赖装配（handler.NewApp），只是通过
// EnableWorkers=true 让消费者在本进程启动；server 进程对应地把
// EnableWorkers 设为 false 即可实现读写/异步分离部署。
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"devflow/internal/cache"
	"devflow/internal/config"
	"devflow/internal/db"
	"devflow/internal/handler"
	"devflow/internal/metrics"
	"devflow/internal/mq"
)

func main() {
	cfg := config.Load()

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	database, err := db.Open(cfg)
	if err != nil {
		log.Fatalf("worker open database: %v", err)
	}
	sqlDB, err := database.DB()
	if err != nil {
		log.Fatalf("worker get sql.DB: %v", err)
	}
	if err := metrics.RegisterDBStats(sqlDB, "devflow"); err != nil {
		log.Fatalf("worker register db stats metrics: %v", err)
	}

	redisClient, err := cache.OpenRedis(rootCtx, cfg.RedisAddr)
	if err != nil {
		log.Fatalf("worker open redis: %v", err)
	}
	if redisClient != nil {
		defer redisClient.Close()
	}

	broker, err := mq.Open(rootCtx, cfg.RabbitMQURL)
	if err != nil {
		log.Fatalf("worker open rabbitmq: %v", err)
	}
	if broker != nil {
		defer broker.Close()
	}

	if broker == nil {
		log.Fatalf("worker requires RABBITMQ_URL to be set")
	}

	app := handler.NewApp(handler.Dependencies{
		Config:        cfg,
		DB:            database,
		RedisClient:   redisClient,
		Broker:        broker,
		EnableWorkers: true,
		Ctx:           rootCtx,
	})

	var metricsSrv *http.Server
	if addr := strings.TrimSpace(cfg.WorkerMetricsAddr); addr != "" && !strings.EqualFold(addr, "off") {
		metricsSrv = &http.Server{
			Addr:              addr,
			Handler:           handler.NewWorkerRouter(app),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       10 * time.Second,
			WriteTimeout:      15 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
		go func() {
			log.Printf("devflow worker metrics listening on %s", addr)
			if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Fatalf("run worker metrics server: %v", err)
			}
		}()
	}

	log.Printf("devflow worker started, consuming MQ queues")
	<-rootCtx.Done()
	if metricsSrv != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
			log.Printf("worker metrics server shutdown error: %v", err)
		}
		cancel()
	}
	log.Printf("devflow worker received shutdown signal, exiting")
}
