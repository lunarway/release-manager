package slack_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	httpinternal "github.com/lunarway/release-manager/internal/http"
	"github.com/lunarway/release-manager/internal/log"
	intslack "github.com/lunarway/release-manager/internal/slack"
	"github.com/nlopes/slack"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
)

func initTestLogger() {
	log.Init(&log.Configuration{
		Level: log.Level{
			Level: zapcore.DebugLevel,
		},
		Development: true,
	})
}

func TestNotifyRelease_postsSquadReleaseChannelsBestEffort(t *testing.T) {
	initTestLogger()

	t.Run("squad channel failure is ignored", func(t *testing.T) {
		slackClient := intslack.MockSlackClient{}
		slackClient.Test(t)
		slackUser := &slack.User{ID: "user-id"}

		slackClient.On("PostMessageContext", mock.Anything, "#releases-dev", mock.Anything, mock.Anything).
			Return("", "", nil).Once()
		slackClient.On("PostMessageContext", mock.Anything, "#squad-alpha-releases-dev", mock.Anything, mock.Anything).
			Return("", "", errors.New("channel_not_found")).Once()
		slackClient.On("GetUserByEmailContext", mock.Anything, "author@corp.com").
			Return(slackUser, nil).Once()
		slackClient.On("PostMessageContext", mock.Anything, slackUser.ID, mock.Anything, mock.Anything).
			Return("", "", nil).Once()

		client, err := intslack.NewClient(&slackClient, nil, "corp.com")
		if !assert.NoError(t, err, "unexpected instantiation error") {
			return
		}

		client.NotifyRelease(context.Background(), intslack.ReleaseOptions{
			Service:           "release-manager",
			ArtifactID:        "artifact-1",
			CommitMessage:     "ship it",
			CommitAuthor:      "Author",
			CommitAuthorEmail: "author@corp.com",
			CommitLink:        "https://example.com",
			Environment:       "dev",
			Releaser:          "Releaser",
			Squad:             "alpha",
		})

		slackClient.AssertExpectations(t)
	})

	t.Run("empty squad skips squad release channel", func(t *testing.T) {
		slackClient := intslack.MockSlackClient{}
		slackClient.Test(t)
		slackUser := &slack.User{ID: "user-id"}

		slackClient.On("PostMessageContext", mock.Anything, "#releases-dev", mock.Anything, mock.Anything).
			Return("", "", nil).Once()
		slackClient.On("GetUserByEmailContext", mock.Anything, "author@corp.com").
			Return(slackUser, nil).Once()
		slackClient.On("PostMessageContext", mock.Anything, slackUser.ID, mock.Anything, mock.Anything).
			Return("", "", nil).Once()

		client, err := intslack.NewClient(&slackClient, nil, "corp.com")
		if !assert.NoError(t, err, "unexpected instantiation error") {
			return
		}

		client.NotifyRelease(context.Background(), intslack.ReleaseOptions{
			Service:           "release-manager",
			ArtifactID:        "artifact-1",
			CommitMessage:     "ship it",
			CommitAuthor:      "Author",
			CommitAuthorEmail: "author@corp.com",
			CommitLink:        "https://example.com",
			Environment:       "dev",
			Releaser:          "Releaser",
		})

		slackClient.AssertExpectations(t)
	})
}

func TestNotifyK8SDeployEvent_postsSquadReleaseChannelBestEffort(t *testing.T) {
	initTestLogger()

	t.Run("squad channel failure is ignored", func(t *testing.T) {
		slackClient := intslack.MockSlackClient{}
		slackClient.Test(t)
		slackUser := &slack.User{ID: "user-id"}

		slackClient.On("GetUserByEmailContext", mock.Anything, "author@corp.com").
			Return(slackUser, nil).Once()
		slackClient.On("PostMessageContext", mock.Anything, slackUser.ID, mock.Anything, mock.Anything).
			Return("", "", nil).Once()
		slackClient.On("PostMessageContext", mock.Anything, "#squad-sentinel-releases-prod", mock.Anything, mock.Anything).
			Return("", "", errors.New("channel_not_found")).Once()

		client, err := intslack.NewClient(&slackClient, nil, "corp.com")
		if !assert.NoError(t, err, "unexpected instantiation error") {
			return
		}

		err = client.NotifyK8SDeployEvent(context.Background(), intslack.NotifyK8sDeployOptions{
			AuthorEmail:   "author@corp.com",
			Environment:   "prod",
			Name:          "deploy",
			AvailablePods: 2,
			DesiredPods:   2,
			ResourceType:  "Deployment",
			ArtifactID:    "artifact-1",
			Squad:         "sentinel",
		})

		assert.NoError(t, err)
		slackClient.AssertExpectations(t)
	})

	t.Run("primary notification error is still returned after squad fan out", func(t *testing.T) {
		slackClient := intslack.MockSlackClient{}
		slackClient.Test(t)

		slackClient.On("GetUserByEmailContext", mock.Anything, "author@corp.com").
			Return(&slack.User{}, errors.New("users_not_found")).Once()
		slackClient.On("PostMessageContext", mock.Anything, "#squad-sentinel-releases-prod", mock.Anything, mock.Anything).
			Return("", "", nil).Once()

		client, err := intslack.NewClient(&slackClient, nil, "corp.com")
		if !assert.NoError(t, err, "unexpected instantiation error") {
			return
		}

		err = client.NotifyK8SDeployEvent(context.Background(), intslack.NotifyK8sDeployOptions{
			AuthorEmail:   "author@corp.com",
			Environment:   "prod",
			Name:          "deploy",
			AvailablePods: 2,
			DesiredPods:   2,
			ResourceType:  "Deployment",
			ArtifactID:    "artifact-1",
			Squad:         "sentinel",
		})

		assert.EqualError(t, err, "users_not_found")
		slackClient.AssertExpectations(t)
	})
}

func TestNotifyEnvironmentRolloutPostsSummary(t *testing.T) {
	initTestLogger()
	messages := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/users.lookupByEmail":
			_, _ = io.WriteString(w, `{"ok":true,"user":{"id":"author-id"}}`)
		case "/chat.postMessage":
			if err := req.ParseForm(); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var attachments []slack.Attachment
			if err := json.Unmarshal([]byte(req.Form.Get("attachments")), &attachments); err != nil || len(attachments) != 1 {
				t.Errorf("expected one Slack attachment: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			messages <- req.Form.Get("channel") + ": " + attachments[0].Text
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			t.Errorf("unexpected Slack API call %s", req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client, err := intslack.NewClient(slack.New("test-token", slack.OptionAPIURL(server.URL+"/")), nil, "corp.com")
	require.NoError(t, err)
	require.NoError(t, client.NotifyK8SDeployEvent(t.Context(), intslack.NotifyK8sDeployOptions{
		AuthorEmail: "author@corp.com", Environment: "prod", Name: "payments", Squad: "alpha",
		ArtifactID: "artifact-2", RolloutWorkloads: []string{"Deployment/api", "StatefulSet/worker"},
	}))
	require.Len(t, messages, 2)
	const summary = ": *payments* is fully rolled out to *prod*.\nAll 2 expected workloads are ready.\nArtifact: *artifact-2*"
	require.Equal(t, "author-id"+summary, <-messages)
	require.Equal(t, "#squad-alpha-releases-prod"+summary, <-messages)
}

func TestNotifyK8SPodErrorEvent_postsSquadReleaseChannelBestEffort(t *testing.T) {
	initTestLogger()

	slackClient := intslack.MockSlackClient{}
	slackClient.Test(t)
	slackUser := &slack.User{ID: "user-id"}

	slackClient.On("GetUserByEmailContext", mock.Anything, "author@corp.com").
		Return(slackUser, nil).Once()
	slackClient.On("PostMessageContext", mock.Anything, slackUser.ID, mock.Anything, mock.Anything).
		Return("", "", nil).Once()
	slackClient.On("PostMessageContext", mock.Anything, "#squad-sentinel-alerts", mock.Anything, mock.Anything).
		Return("", "", nil).Once()
	slackClient.On("PostMessageContext", mock.Anything, "#squad-sentinel-releases-dev", mock.Anything, mock.Anything).
		Return("", "", errors.New("channel_not_found")).Once()

	client, err := intslack.NewClient(&slackClient, nil, "corp.com")
	if !assert.NoError(t, err, "unexpected instantiation error") {
		return
	}

	err = client.NotifyK8SPodErrorEvent(context.Background(), &httpinternal.PodErrorEvent{
		PodName:     "pod-1",
		AuthorEmail: "author@corp.com",
		Environment: "dev",
		ArtifactID:  "artifact-1",
		Squad:       "sentinel",
		AlertSquad:  "#squad-sentinel-alerts",
	})

	assert.NoError(t, err)
	slackClient.AssertExpectations(t)
}
