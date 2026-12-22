package flow

import (
	"context"
	"time"

	"github.com/lunarway/release-manager/internal/artifact"
	"github.com/lunarway/release-manager/internal/intent"
	"go.opentelemetry.io/otel/attribute"
)

type DescribeReleaseResponse struct {
	Releases []Release
}

type Release struct {
	DefaultNamespaces bool
	ReleaseIndex      int
	Artifact          artifact.Spec
	ReleasedAt        time.Time
	ReleasedByEmail   string
	ReleasedByName    string
	Intent            intent.Intent
}

// DescribeRelease returns the most recent matching releases without checking
// out historical commits.
func (s *Service) DescribeRelease(ctx context.Context, environment, service string, count int) (DescribeReleaseResponse, error) {
	span, ctx := s.Tracer.FromCtx(ctx, "flow.DescribeRelease")
	span.SetAttributes(attribute.Int("count", count))
	defer span.End()

	history, err := s.Git.ReleaseHistory(ctx, environment, service, count)
	if err != nil {
		return DescribeReleaseResponse{}, err
	}
	var releases []Release
	for i, item := range history {
		releases = append(releases, Release{
			DefaultNamespaces: item.Namespace == environment,
			ReleaseIndex:      i,
			Artifact:          item.Artifact,
			ReleasedAt:        item.ReleasedAt,
			ReleasedByEmail:   item.Info.ReleasedBy.Email,
			ReleasedByName:    item.Info.ReleasedBy.Name,
			Intent:            item.Info.Intent,
		})
	}
	return DescribeReleaseResponse{Releases: releases}, nil
}
