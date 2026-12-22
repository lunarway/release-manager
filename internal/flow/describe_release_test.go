package flow

import (
	"context"
	"testing"
	"time"

	"github.com/lunarway/release-manager/internal/artifact"
	"github.com/lunarway/release-manager/internal/commitinfo"
	"github.com/lunarway/release-manager/internal/git"
	"github.com/lunarway/release-manager/internal/intent"
	"github.com/lunarway/release-manager/internal/tracing"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestDescribeRelease(t *testing.T) {
	gitService := &MockGitService{}
	releasedAt := time.Unix(100, 0)
	rollback := intent.NewRollback("previous")
	gitService.On("ReleaseHistory", mock.Anything, "prod", "svc", 2).Return([]git.HistoricalRelease{
		{
			Namespace: "prod", Artifact: artifact.Spec{ID: "current"}, ReleasedAt: releasedAt,
			Info: commitinfo.CommitInfo{ReleasedBy: commitinfo.NewPersonInfo("Test", "test@example.com"), Intent: rollback},
		},
		{Namespace: "ops", Artifact: artifact.Spec{ID: "older"}},
	}, nil).Once()
	s := &Service{Git: gitService, Tracer: tracing.NewNoop()}

	response, err := s.DescribeRelease(context.Background(), "prod", "svc", 2)
	require.NoError(t, err)
	require.Equal(t, []Release{
		{
			DefaultNamespaces: true, ReleaseIndex: 0, Artifact: artifact.Spec{ID: "current"}, ReleasedAt: releasedAt,
			ReleasedByName: "Test", ReleasedByEmail: "test@example.com", Intent: rollback,
		},
		{ReleaseIndex: 1, Artifact: artifact.Spec{ID: "older"}},
	}, response.Releases)
	gitService.AssertExpectations(t)
}
