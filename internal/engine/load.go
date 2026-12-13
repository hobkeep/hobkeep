package engine

import (
	"context"
	"os"
	"time"

	"github.com/hobkeep/hobkeep/internal/hardware"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/load"
	"github.com/hobkeep/hobkeep/internal/stack"
	"github.com/hobkeep/hobkeep/internal/storage"
)

// loadLoop samples how busy the machine is while the dashboards are on.
func (s *Server) loadLoop(ctx context.Context) {
	if s.stack == nil || !s.stack.sampleLoad {
		return
	}
	sampler := &load.Sampler{
		ReadFile: os.ReadFile,
		GPU: func(ctx context.Context) ([]hardware.GPULoad, error) {
			return hardware.ReadGPULoad(ctx, hardware.ExecRunner{})
		},
		Disk: s.modelsDisk,
	}
	t := time.NewTicker(load.Every)
	defer t.Stop()
	for {
		s.sampleLoad(ctx, sampler, time.Now().UTC())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Server) sampleLoad(ctx context.Context, sampler *load.Sampler, now time.Time) {
	root, err := s.stack.home()
	if err != nil || !stack.DashboardsOn(root) {
		return
	}
	// An unreadable pause record counts as a game, as it does elsewhere.
	p, err := stack.Paused(root)
	_ = sampler.Take(ctx, now, p == nil && err == nil).Write(home.At(root).EdgeLoad())
}

func (s *Server) modelsDisk() (total, free uint64, err error) {
	root, err := s.stack.home()
	if err != nil {
		return 0, 0, err
	}
	dir, err := storage.ModelsDir(root)
	if err != nil {
		return 0, 0, err
	}
	v, err := storage.VolumeOf(dir)
	return v.Total, v.Free, err
}
