package notification

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
)

// DirectCredential is application-scoped. It cannot override the provider host.
// A shared notifier may have credentials belonging to multiple tenants.
type DirectCredential struct {
	Replies   *ReplyConfig                `json:"replies,omitempty"`
	Tenant    string                      `json:"tenant"`
	Provider  domain.NotificationProvider `json:"provider"`
	BotToken  string                      `json:"bot_token"`
	AppID     string                      `json:"app_id"`
	AppSecret string                      `json:"app_secret"`
	RobotCode string                      `json:"robot_code"`
}

var errDirect = errors.New("direct notification failed")

func (s Sender) direct(ctx context.Context, d domain.NotificationDelivery, c *DirectCredential) (int, error) {
	p := d.Destination.Provider
	if c == nil || c.Provider != p || c.Tenant == "" || c.Tenant != d.TenantSlug || !p.ValidRecipient(d.Recipient) || (d.Event.Duty == nil) == (d.ReplyFeedback == nil) {
		return 0, errDirect
	}
	client := http.Client{Timeout: 15 * time.Second}
	if s.Client != nil {
		client = *s.Client
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	post := func(endpoint, key, auth string, input, result any) (int, error) {
		body, err := json.Marshal(input)
		if err != nil {
			return 0, errDirect
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return 0, errDirect
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		if key != "" {
			req.Header.Set(key, auth)
			req.Header.Set("Idempotency-Key", d.ID.String())
		}
		res, err := client.Do(req)
		if err != nil {
			return 0, errDirect
		}
		defer res.Body.Close()
		status := res.StatusCode
		if status < 200 || status >= 300 {
			return status, errDirect
		}
		raw, err := io.ReadAll(io.LimitReader(res.Body, 65537))
		if err != nil || len(raw) > 65536 || json.Unmarshal(raw, result) != nil {
			return status, errDirect
		}
		return status, nil
	}
	var message string
	if d.ReplyFeedback != nil {
		message = feedbackMessage(d)
	} else {
		message = notificationTitle(d.Event) + "\n" + notificationMessage(d.Event)
		if s.EnableReplies && c.replyReady() && d.ReplyCode != "" {
			message += replyInstructions(d, c.Replies.Decisions)
		}
	}
	var status int
	var err error
	switch p {
	case domain.NotificationSlackDM:
		if c.BotToken == "" {
			return 0, errDirect
		}
		var res struct {
			OK      bool   `json:"ok"`
			Channel string `json:"channel"`
		}
		status, err = post("https://slack.com/api/chat.postMessage", "Authorization", "Bearer "+c.BotToken, map[string]any{
			"channel": d.Recipient, "text": message, "mrkdwn": false, "unfurl_links": false, "unfurl_media": false, "client_msg_id": d.ID.String()}, &res)
		if !res.OK || len(res.Channel) < 2 || res.Channel[0] != 'D' {
			return status, errDirect
		}
	case domain.NotificationFeishuDM:
		if c.AppID == "" || c.AppSecret == "" {
			return 0, errDirect
		}
		var token struct {
			Code  *int   `json:"code"`
			Token string `json:"tenant_access_token"`
		}
		status, err = post("https://open.feishu.cn/open-apis/auth/v3/tenant_access_token/internal", "", "", map[string]string{"app_id": c.AppID, "app_secret": c.AppSecret}, &token)
		if err != nil || token.Code == nil || *token.Code != 0 || token.Token == "" {
			return status, errDirect
		}
		var res struct {
			Code *int `json:"code"`
			Data struct {
				ID string `json:"message_id"`
			} `json:"data"`
		}
		content, _ := json.Marshal(map[string]string{"text": message})
		status, err = post("https://open.feishu.cn/open-apis/im/v1/messages?receive_id_type=open_id", "Authorization", "Bearer "+token.Token, map[string]string{
			"receive_id": d.Recipient, "msg_type": "text", "content": string(content), "uuid": d.ID.String()}, &res)
		if res.Code == nil || *res.Code != 0 || res.Data.ID == "" {
			return status, errDirect
		}
	case domain.NotificationDingTalkDM:
		if c.AppID == "" || c.AppSecret == "" || c.RobotCode == "" {
			return 0, errDirect
		}
		var token struct {
			Token string `json:"accessToken"`
		}
		status, err = post("https://api.dingtalk.com/v1.0/oauth2/accessToken", "", "", map[string]string{"appKey": c.AppID, "appSecret": c.AppSecret}, &token)
		if err != nil || token.Token == "" {
			return status, errDirect
		}
		var res struct {
			Key     string   `json:"processQueryKey"`
			Invalid []string `json:"invalidStaffIdList"`
			Limited []string `json:"flowControlledStaffIdList"`
		}
		content, _ := json.Marshal(map[string]string{"content": message})
		status, err = post("https://api.dingtalk.com/v1.0/robot/oToMessages/batchSend", "x-acs-dingtalk-access-token", token.Token, map[string]any{
			"robotCode": c.RobotCode, "userIds": []string{d.Recipient}, "msgKey": "sampleText", "msgParam": string(content)}, &res)
		if res.Key == "" || len(res.Invalid) > 0 || len(res.Limited) > 0 {
			return status, errDirect
		}
	default:
		return 0, errDirect
	}
	return status, err
}
