package application

import (
	"context"

	"github.com/AkatukiSora/personal-os/internal/capture/domain"
)

type Repository interface {
	Save(context.Context, domain.Capture) (domain.Capture, error)
	List(context.Context) ([]domain.Capture, error)
}

type Captures struct {
	repository Repository
}

func NewCaptures(repository Repository) *Captures {
	return &Captures{repository: repository}
}

func (c *Captures) Save(ctx context.Context, id domain.ID, body string) (domain.Capture, error) {
	capture, err := domain.New(id, body)
	if err != nil {
		return domain.Capture{}, err
	}
	return c.repository.Save(ctx, capture)
}

func (c *Captures) List(ctx context.Context) ([]domain.Capture, error) {
	return c.repository.List(ctx)
}
