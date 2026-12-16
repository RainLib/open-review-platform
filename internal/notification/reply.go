package notification

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

type ReplyConfig struct {
	Workspace         string `json:"workspace"`
	SigningSecret     string `json:"signing_secret"`
	EncryptKey        string `json:"encrypt_key"`
	VerificationToken string `json:"verification_token"`
	Decisions         bool   `json:"decisions"`
}

func (c *DirectCredential) replyReady() bool {
	if c == nil || c.Replies == nil || c.Replies.Workspace == "" {
		return false
	}
	switch c.Provider {
	case domain.NotificationSlackDM:
		return c.AppID != "" && c.Replies.SigningSecret != ""
	case domain.NotificationFeishuDM:
		return c.AppID != "" && c.Replies.EncryptKey != "" && c.Replies.VerificationToken != ""
	case domain.NotificationDingTalkDM:
		return c.AppSecret != "" && c.RobotCode != ""
	}
	return false
}

var commands = map[string]string{
	"收到": "ack", "补充": "note", "答复": "answer", "申请接管": "request_takeover",
	"批准计划": "approve_plan", "同意接管": "approve_takeover", "拒绝接管": "decline_takeover",
}
var commandPattern = regexp.MustCompile(`(?s)^([^\s]{1,32})[ \t]+([0-9a-fA-F]{12})(?:[ \t\n]+(.*))?$`)

func parseReply(in *domain.DirectReply, text string) bool {
	parts := commandPattern.FindStringSubmatch(strings.TrimSpace(text))
	if parts == nil {
		return false
	}
	in.Code = strings.ToUpper(parts[2])
	in.Text = strings.TrimSpace(parts[3])
	in.Command = commands[parts[1]]
	if in.Command == "" {
		in.Command = "unknown"
	}
	return true
}

func replyInstructions(d domain.NotificationDelivery, decisions bool) string {
	code := d.ReplyCode
	opts := []string{"收到 " + code, "补充 " + code + " 说明"}
	action := d.Event.Duty.Action
	switch {
	case d.IsHandler && (action == "answer" || action == "clarify"):
		opts = append(opts, "答复 "+code+" 业务选择")
	case d.IsHandler && decisions && action == "approve":
		opts = append(opts, "批准计划 "+code)
	case d.IsHandler && decisions && action == "handoff":
		opts = append(opts, "同意接管 "+code, "拒绝接管 "+code)
	}
	if action != "handoff" && action != "reconcile" {
		opts = append(opts, "申请接管 "+code)
	}
	return "\n\n请先在控制台核对内容。仅回复一条命令，使用最新待办码，勿发密钥。\n" + strings.Join(opts, "\n")
}

func feedbackMessage(d domain.NotificationDelivery) string {
	r := d.ReplyFeedback
	msg := map[string]string{
		"stale":     "待办已变化或过期，请使用最新私信或查看控制台。",
		"invalid":   "命令或内容格式有误，请按原消息中的示例回复。",
		"forbidden": "当前账号无此操作权限或应用未开放此操作。",
		"blocked":   "当前条件不允许执行，请在控制台核对任务状态和权限。",
	}[r.Result]
	if r.Result == "applied" {
		msg = map[string]string{
			"ack": "已确认收到。待办仍需处理，计时继续。", "note": "已记录补充说明，待办仍保留。",
			"answer": "已记录答复，请在控制台查看执行进度。", "request_takeover": "已提交接管申请，请等待审批和交接确认。",
			"approve_plan": "已批准计划。请在控制台跟踪执行。", "approve_takeover": "已同意接管，仍需在控制台核对并确认交接。",
			"decline_takeover": "已拒绝接管申请。",
		}[r.Command]
	}
	return "Orca · " + d.ReplyCode + "\n" + msg
}

type FeedbackStore interface {
	ClaimReplyFeedback(context.Context) (domain.NotificationDelivery, bool, error)
	FinishReplyFeedback(context.Context, uuid.UUID, int, bool) error
}
type FeedbackWorker struct {
	Store  FeedbackStore
	Sender DeliverySender
}

func (w FeedbackWorker) DeliverOne(ctx context.Context) (bool, error) {
	d, ok, err := w.Store.ClaimReplyFeedback(ctx)
	if err != nil || !ok || d.ReplyFeedback == nil {
		return ok, err
	}
	send, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, err = w.Sender.Send(send, d)
	return true, w.Store.FinishReplyFeedback(ctx, d.ID, d.Attempt, err == nil)
}
func (w FeedbackWorker) Run(ctx context.Context) {
	for ctx.Err() == nil {
		worked, err := w.DeliverOne(ctx)
		if err == nil && worked {
			continue
		}
		if err != nil && ctx.Err() == nil {
			slog.Error("DM reply receipt unavailable")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
