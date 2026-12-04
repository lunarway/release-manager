package slack

import (
	"context"
	"fmt"
	"strings"

	"github.com/lunarway/release-manager/internal/http"
	"github.com/lunarway/release-manager/internal/log"
	"github.com/nlopes/slack"
	"github.com/pkg/errors"
)

type SlackClient interface {
	GetUserByEmailContext(ctx context.Context, email string) (*slack.User, error)
	UpdateMessage(channelID, timestamp string, options ...slack.MsgOption) (string, string, string, error)
	PostMessage(channelID string, options ...slack.MsgOption) (string, string, error)
	PostMessageContext(ctx context.Context, channelID string, options ...slack.MsgOption) (string, string, error)
}

type Client struct {
	client        SlackClient
	emailMappings map[string]string
	muteOptions   MuteOptions
	emailSuffix   string
}

type MuteOptions struct {
	Kubernetes          bool
	Policy              bool
	ReleaseProcessed    bool
	Releases            bool
	BuildStatus         bool
	ReleaseManagerError bool
}

var (
	// ErrUnknownEmail indicates that an email is not from the specified domain
	// and no email mapping exists
	ErrUnknownEmail = errors.New("not an accepted email domain")
)

func NewClient(slackClient SlackClient, emailMappings map[string]string, emailSuffix string) (*Client, error) {
	if slackClient == nil {
		log.Infof("slack: skipping: no token, so no slack notification")
		return &Client{
			muteOptions: MuteOptions{
				Kubernetes:          true,
				Policy:              true,
				ReleaseProcessed:    true,
				Releases:            true,
				BuildStatus:         true,
				ReleaseManagerError: true,
			},
		}, nil
	}

	log.Infof("slack: new client: initialized with emailMappings: %+v", emailMappings)
	client := Client{
		client:        slackClient,
		emailMappings: emailMappings,
		muteOptions:   MuteOptions{},
		emailSuffix:   emailSuffix,
	}
	return &client, nil
}

func NewMuteableClient(slackClient SlackClient, emailMappings map[string]string, emailSuffix string, muteOptions MuteOptions) (*Client, error) {
	client, err := NewClient(slackClient, emailMappings, emailSuffix)
	if err != nil {
		return nil, err
	}
	client.muteOptions = muteOptions
	return client, nil
}

func (c *Client) getIdByEmail(ctx context.Context, email string) (string, error) {
	if !strings.HasSuffix(email, c.emailSuffix) {
		// check for fallback emails
		companyEmail, ok := c.emailMappings[email]
		if !ok {
			// we log this error up front as it is a signal to operators that emails
			// cannot be mapped to slack IDs. This should be fixed by either user
			// using a valid email for commits for the slack space or by adding a
			// mapping to a valid email. We still return the error to let the caller
			// take appropriate action, eg. retries.
			log.WithContext(ctx).Errorf("%s is not a %s email and no mapping exist", email, c.emailSuffix)
			return "", ErrUnknownEmail
		}
		email = companyEmail
	}
	user, err := c.client.GetUserByEmailContext(ctx, email)
	if err != nil {
		return "", err
	}
	return user.ID, nil
}

func (c *Client) UpdateSlackBuildStatus(channel, title, titleLink, text, color, timestamp string) (string, string, error) {
	if c.muteOptions.BuildStatus {
		return "", "", nil
	}

	asUser := slack.MsgOptionAsUser(true)
	attachments := slack.MsgOptionAttachments(slack.Attachment{
		Title:      title,
		TitleLink:  titleLink,
		Color:      color,
		Text:       text,
		MarkdownIn: []string{"text", "fields"},
	})
	respChannel, timestamp, _, err := c.client.UpdateMessage(channel, timestamp, asUser, attachments)
	if err != nil {
		return "", "", err
	}
	return respChannel, timestamp, nil
}

func (c *Client) PostSlackBuildStarted(email, title, titleLink, text, color string) (string, string, error) {
	if c.muteOptions.BuildStatus {
		return "", "", nil
	}

	userID, err := c.getIdByEmail(context.Background(), email)
	if err != nil {
		return "", "", err
	}
	asUser := slack.MsgOptionAsUser(true)
	attachments := slack.MsgOptionAttachments(slack.Attachment{
		Title:      title,
		TitleLink:  titleLink,
		Color:      color,
		Text:       text,
		MarkdownIn: []string{"text", "fields"},
	})

	respChannel, timestamp, err := c.client.PostMessage(userID, asUser, attachments)
	if err != nil {
		return "", "", err
	}
	return respChannel, timestamp, err
}

type ReleaseOptions struct {
	Service           string
	ArtifactID        string
	CommitSHA         string
	CommitLink        string
	CommitMessage     string
	CommitAuthor      string
	CommitAuthorEmail string
	Releaser          string
	Squad             string
	Environment       string
}

func (c *Client) NotifyRelease(ctx context.Context, releaseOptions ReleaseOptions) {
	err := c.notifySlackReleasesChannel(ctx, releaseOptions)
	if err != nil {
		log.WithContext(ctx).Errorf("flow.NotifyReleaseHook: failed to post releases slack message: %v", err)
	}

	err = c.notifyAuthorEventProcessed(ctx, releaseOptions)
	if err != nil {
		log.WithContext(ctx).Errorf("flow.NotifyReleaseHook: failed to post slack event processed message to author: %v", err)
	}
}

func (c *Client) notifySlackReleasesChannel(ctx context.Context, options ReleaseOptions) error {
	if c.muteOptions.Releases {
		return nil
	}

	asUser := slack.MsgOptionAsUser(true)
	attachments := slack.MsgOptionAttachments(slack.Attachment{
		Title:      fmt.Sprintf("%s (%s)", options.Service, options.ArtifactID),
		TitleLink:  options.CommitLink,
		Color:      MsgColorGreen,
		Text:       fmt.Sprintf("*Author:* %s, *Releaser:* %s\n*Message:* _%s_", options.CommitAuthor, options.Releaser, options.CommitMessage),
		MarkdownIn: []string{"text", "fields"},
	})
	_, _, err := c.client.PostMessageContext(ctx, fmt.Sprintf("#releases-%s", options.Environment), asUser, attachments)
	c.notifySquadReleaseChannelBestEffort(ctx, options.Squad, options.Environment, asUser, attachments)
	return err
}

type BuildsOptions struct {
	Service       string
	ArtifactID    string
	Branch        string
	CommitSHA     string
	CommitLink    string
	CommitMessage string
	CommitAuthor  string
	CIJobURL      string
	Color         string
}

func (c *Client) NotifySlackBuildsChannel(options BuildsOptions) error {
	asUser := slack.MsgOptionAsUser(true)
	attachments := slack.MsgOptionAttachments(slack.Attachment{
		Title:      fmt.Sprintf("%s (%s)", options.Service, options.ArtifactID),
		TitleLink:  options.CIJobURL,
		Color:      options.Color,
		Text:       fmt.Sprintf("*Author:* %s (<%s|%s>)\n*Message:* _%s_", options.CommitAuthor, options.CommitLink, options.CommitSHA[0:10], options.CommitMessage),
		MarkdownIn: []string{"text", "fields"},
	})
	_, _, err := c.client.PostMessage("#builds", asUser, attachments)
	if err != nil {
		return err
	}
	return err
}

func (c *Client) NotifySlackPolicyFailed(ctx context.Context, email, title, errorMessage string) error {
	if c.muteOptions.Policy {
		return nil
	}
	userID, err := c.getIdByEmail(ctx, email)
	if err != nil {
		return err
	}
	asUser := slack.MsgOptionAsUser(true)
	attachments := slack.MsgOptionAttachments(slack.Attachment{
		Title:      title,
		Color:      MsgColorRed,
		Text:       formatErrorMessage(errorMessage),
		MarkdownIn: []string{"text", "fields"},
	})
	_, _, err = c.client.PostMessageContext(ctx, userID, asUser, attachments)
	if err != nil {
		return err
	}
	return nil
}

func (c *Client) NotifySlackPolicySucceeded(ctx context.Context, email, title, message string) error {
	if c.muteOptions.Policy {
		return nil
	}
	userID, err := c.getIdByEmail(ctx, email)
	if err != nil {
		return err
	}
	asUser := slack.MsgOptionAsUser(true)
	attachments := slack.MsgOptionAttachments(slack.Attachment{
		Title:      title,
		Color:      MsgColorGreen,
		Text:       message,
		MarkdownIn: []string{"text", "fields"},
	})

	_, _, err = c.client.PostMessageContext(ctx, userID, asUser, attachments)
	if err != nil {
		return err
	}
	return nil
}

func (c *Client) notifyAuthorEventProcessed(ctx context.Context, options ReleaseOptions) error {
	if c.muteOptions.ReleaseProcessed {
		return nil
	}
	userID, err := c.getIdByEmail(ctx, options.CommitAuthorEmail)
	if err != nil {
		return err
	}
	asUser := slack.MsgOptionAsUser(true)
	attachments := slack.MsgOptionAttachments(slack.Attachment{
		Title:      ":rocket: Release Manager :white_check_mark:",
		Color:      MsgColorGreen,
		Text:       fmt.Sprintf("Release for *%s* in %s processed\n*Message*: %s \n*Commit URL*: %s\n*Artifact ID*: %s", options.Service, options.Environment, options.CommitMessage, options.CommitLink, options.ArtifactID),
		MarkdownIn: []string{"text", "fields"},
	})
	_, _, err = c.client.PostMessageContext(ctx, userID, asUser, attachments)
	if err != nil {
		return err
	}

	return nil
}

type NotifyK8sDeployOptions struct {
	AuthorEmail      string
	Environment      string
	Name             string
	AvailablePods    int32
	DesiredPods      int32
	ResourceType     string
	ArtifactID       string
	Squad            string
	RolloutWorkloads []string
}

func (c *Client) NotifyK8SDeployEvent(ctx context.Context, event NotifyK8sDeployOptions) error {
	if c.muteOptions.Kubernetes {
		return nil
	}
	asUser := slack.MsgOptionAsUser(true)
	title := fmt.Sprintf(":kubernetes: k8s (%s) :white_check_mark:", event.Environment)
	message := fmt.Sprintf("%s deployed\n%d/%d pods are running (%s)\nArtifact: *%s*", event.Name, event.AvailablePods, event.DesiredPods, event.ResourceType, event.ArtifactID)
	if len(event.RolloutWorkloads) > 0 {
		title = ":rocket: Release Manager :white_check_mark:"
		message = fmt.Sprintf("*%s* is fully rolled out to *%s*.\nAll %d expected workloads are ready.\nArtifact: *%s*", event.Name, event.Environment, len(event.RolloutWorkloads), event.ArtifactID)
	}
	attachments := slack.MsgOptionAttachments(slack.Attachment{
		Title:      title,
		Color:      MsgColorGreen,
		Text:       message,
		MarkdownIn: []string{"text", "fields"},
	})
	var err error
	userID, err := c.getIdByEmail(ctx, event.AuthorEmail)
	if err == nil {
		_, _, err = c.client.PostMessageContext(ctx, userID, asUser, attachments)
	}
	c.notifySquadReleaseChannelBestEffort(ctx, event.Squad, event.Environment, asUser, attachments)
	return err
}

type NotifyReleaseFailedOptions struct {
	PodName     string
	Namespace   string
	Errors      []string
	AuthorEmail string
	Environment string
	ArtifactID  string
	Squad       string
	AlertSquad  string
}

func (c *Client) NotifyReleaseFailedEvent(ctx context.Context, event NotifyReleaseFailedOptions) error {
	userID, err := c.getIdByEmail(ctx, event.AuthorEmail)
	if err != nil {
		return err
	}
	asUser := slack.MsgOptionAsUser(true)
	fields := make([]slack.AttachmentField, 0)
	for _, errMsg := range event.Errors {
		fields = append(fields, slack.AttachmentField{

			Title: fmt.Sprintf("Fail reason"),
			Value: formatErrorMessage(errMsg),
			Short: false,
		})
	}

	attachments := slack.MsgOptionAttachments(slack.Attachment{
		Title:      fmt.Sprintf("release (%s) :no_entry:", event.Environment),
		Color:      MsgColorRed,
		Text:       fmt.Sprintf("artifact: %s", event.ArtifactID),
		MarkdownIn: []string{"text", "fields"},
		Fields:     fields,
	})
	_, _, err = c.client.PostMessageContext(ctx, userID, asUser, attachments)
	if err != nil {
		return err
	}
	return nil
}

func (c *Client) NotifyK8SPodErrorEvent(ctx context.Context, event *http.PodErrorEvent) error {
	if c.muteOptions.Kubernetes {
		return nil
	}
	asUser := slack.MsgOptionAsUser(true)
	var fields []slack.AttachmentField
	for _, container := range event.Errors {
		fields = append(fields, slack.AttachmentField{
			Title: fmt.Sprintf("Container: %s (%s)", container.Name, container.Type),
			Value: formatErrorMessage(container.ErrorMessage),
			Short: false,
		})
	}
	attachments := slack.MsgOptionAttachments(slack.Attachment{
		Title:      fmt.Sprintf(":kubernetes: k8s (%s) :no_entry:", event.Environment),
		Text:       fmt.Sprintf("Pod Error: %s\nArtifact: *%s*", event.PodName, event.ArtifactID),
		Color:      "#e24d42",
		MarkdownIn: []string{"text", "fields"},
		Fields:     fields,
	})
	var err error
	userID, err := c.getIdByEmail(ctx, event.AuthorEmail)
	if err == nil {
		_, _, err = c.client.PostMessageContext(ctx, userID, asUser, attachments)
	}
	var alertErr error
	if event.AlertSquad != "" {
		_, _, alertErr = c.client.PostMessageContext(ctx, event.AlertSquad, asUser, attachments)
	}
	c.notifySquadReleaseChannelBestEffort(ctx, event.Squad, event.Environment, asUser, attachments)
	if err != nil {
		return err
	}
	return alertErr
}

func (c *Client) NotifyK8SJobErrorEvent(ctx context.Context, event *http.JobErrorEvent) error {
	if c.muteOptions.Kubernetes {
		return nil
	}
	asUser := slack.MsgOptionAsUser(true)
	var fields []slack.AttachmentField
	for _, condition := range event.Errors {
		fields = append(fields, slack.AttachmentField{
			Title: fmt.Sprintf("Reason: %s", condition.Reason),
			Value: formatErrorMessage(condition.Message),
			Short: false,
		})
	}
	attachments := slack.MsgOptionAttachments(slack.Attachment{
		Title:      fmt.Sprintf(":kubernetes: k8s (%s) :no_entry:", event.Environment),
		Text:       fmt.Sprintf("Job Error: %s\nArtifact: *%s*", event.JobName, event.ArtifactID),
		Color:      "#e24d42",
		MarkdownIn: []string{"text", "fields"},
		Fields:     fields,
	})
	var err error
	userID, err := c.getIdByEmail(ctx, event.AuthorEmail)
	if err == nil {
		_, _, err = c.client.PostMessageContext(ctx, userID, asUser, attachments)
	}
	c.notifySquadReleaseChannelBestEffort(ctx, event.Squad, event.Environment, asUser, attachments)
	return err
}

func (c *Client) notifySquadReleaseChannelBestEffort(ctx context.Context, squad, environment string, options ...slack.MsgOption) {
	channel := squadReleaseChannel(squad, environment)
	if channel == "" {
		return
	}
	_, _, err := c.client.PostMessageContext(ctx, channel, options...)
	if err != nil {
		log.WithContext(ctx).
			With("channel", channel).
			Infof("slack: skipping squad release channel notification: %v", err)
	}
}

func squadReleaseChannel(squad, environment string) string {
	squad = strings.TrimSpace(squad)
	environment = strings.TrimSpace(environment)
	if squad == "" || environment == "" {
		return ""
	}
	return fmt.Sprintf("#squad-%s-releases-%s", squad, environment)
}

func (c *Client) NotifyReleaseManagerError(ctx context.Context, msgType, service, environment, branch, namespace, actorEmail string, inputErr error) error {
	if c.muteOptions.ReleaseManagerError {
		return nil
	}
	userID, err := c.getIdByEmail(ctx, actorEmail)
	if err != nil {
		// If user id somehow couldn't be found, post the message to fallback channel
		log.With("actorEmail", actorEmail).Infof("slack: skipping: no user id found, so no slack notification")
		return nil
	}

	asUser := slack.MsgOptionAsUser(true)
	attachments := slack.MsgOptionAttachments(slack.Attachment{
		Title:      ":boom: Release Manager failed :x:",
		Color:      MsgColorRed,
		Text:       generateSlackMessage(msgType, service, environment, branch, namespace, inputErr),
		MarkdownIn: []string{"text", "fields"},
	})
	_, _, err = c.client.PostMessageContext(ctx, userID, asUser, attachments)
	if err != nil {
		return err
	}
	return nil
}

func generateSlackMessage(msgType, service, environment, branch, namespace string, err error) string {
	switch {
	case msgType == "promote" && service != "" && environment != "" && branch != "":
		return fmt.Sprintf("Failed promoting %s #%s in %s. Validate the options you used and try promoting again.\nError: %s", service, branch, environment, err)
	case msgType == "release.branch" && service != "" && environment != "" && branch != "":
		return fmt.Sprintf("Failed releasing %s #%s to %s. Validate the options you used and try releasing again.\nError: %s", service, branch, environment, err)
	default:
		return fmt.Sprintf("Failed handling event in release manager for:\nEvent: %s\nService: %s\nEnvironment: %s\nBranch: %s\nNamespace: %s\nError: %s", msgType, service, environment, branch, namespace, err)
	}
}

func formatErrorMessage(errorMessage string) string {
	if errorMessage == "" { //error message is only formatted if there is one
		return errorMessage
	}
	return fmt.Sprintf("```%s```", errorMessage)
}
