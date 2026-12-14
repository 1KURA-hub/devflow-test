package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"devflow/internal/mq"
	"devflow/internal/response"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

const defaultReadinessTimeout = time.Second

// ReadinessCheck describes a single dependency health probe executed by /readyz.
type ReadinessCheck struct {
	Name    string
	Check   func(ctx context.Context) error
	Skipped bool
}

type dependencyCheckStatus struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

func defaultReadinessChecks(database *gorm.DB, redisClient *redis.Client, broker *mq.Broker) []ReadinessCheck {
	checks := []ReadinessCheck{
		{
			Name: "mysql",
			Check: func(ctx context.Context) error {
				if database == nil {
					return errors.New("mysql database is unavailable")
				}
				sqlDB, err := database.DB()
				if err != nil {
					return err
				}
				return sqlDB.PingContext(ctx)
			},
		},
	}

	if redisClient == nil {
		checks = append(checks, ReadinessCheck{Name: "redis", Skipped: true})
	} else {
		checks = append(checks, ReadinessCheck{
			Name: "redis",
			Check: func(ctx context.Context) error {
				return redisClient.Ping(ctx).Err()
			},
		})
	}

	if broker == nil {
		checks = append(checks, ReadinessCheck{Name: "rabbitmq", Skipped: true})
	} else {
		checks = append(checks, ReadinessCheck{
			Name: "rabbitmq",
			Check: func(ctx context.Context) error {
				return broker.Ping(ctx)
			},
		})
	}

	return checks
}

func (a *App) healthz(c *gin.Context) {
	response.OK(c, gin.H{
		"status": "ok",
		"app":    "devflow",
		"env":    a.cfg.AppEnv,
	})
}

func (a *App) readyz(c *gin.Context) {
	timeout := a.readinessTimeout
	if timeout <= 0 {
		timeout = defaultReadinessTimeout
	}

	results := make([]dependencyCheckStatus, len(a.readinessChecks))
	var wg sync.WaitGroup

	for i, check := range a.readinessChecks {
		if check.Skipped {
			results[i] = dependencyCheckStatus{Status: "skipped"}
			continue
		}
		wg.Add(1)
		go func(idx int, rc ReadinessCheck) {
			defer wg.Done()
			checkCtx, cancel := context.WithTimeout(c.Request.Context(), timeout)
			defer cancel()

			var err error
			if rc.Check == nil {
				err = errors.New("readiness check is not configured")
			} else {
				err = rc.Check(checkCtx)
			}
			if err != nil {
				results[idx] = dependencyCheckStatus{
					Status: "error",
					Error:  err.Error(),
				}
				return
			}
			results[idx] = dependencyCheckStatus{Status: "ok"}
		}(i, check)
	}
	wg.Wait()

	checks := make(map[string]dependencyCheckStatus, len(a.readinessChecks))
	var failed []string
	for i, check := range a.readinessChecks {
		checks[check.Name] = results[i]
		if results[i].Status == "error" {
			failed = append(failed, check.Name)
		}
	}

	if len(failed) == 0 {
		response.OK(c, gin.H{
			"status": "ready",
			"checks": checks,
		})
		return
	}

	c.JSON(http.StatusServiceUnavailable, response.Body{
		Code:    http.StatusServiceUnavailable,
		Message: "not ready: " + strings.Join(failed, ", "),
		Data: gin.H{
			"status": "not_ready",
			"checks": checks,
		},
	})
}
