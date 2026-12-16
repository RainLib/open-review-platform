package notification

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

type ReplyStore interface {
	ReplyDestination(context.Context, uuid.UUID) (domain.NotificationDestination, string, error)
	ApplyDirectReply(context.Context, domain.DirectReply) error
}
type ReplyHandler struct {
	Store    ReplyStore
	Resolver CredentialResolver
	Now      func() time.Time
}

func (h ReplyHandler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/dm/{destination}", h.receive)
	return mux
}

func (h ReplyHandler) receive(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, err := uuid.Parse(r.PathValue("destination"))
	if err != nil || id == uuid.Nil {
		w.WriteHeader(404)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		w.WriteHeader(413)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2200*time.Millisecond)
	defer cancel()
	n, tenant, err := h.Store.ReplyDestination(ctx, id)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if !n.Provider.Direct() {
		w.WriteHeader(404)
		return
	}
	credential, err := h.Resolver.Resolve(ctx, n.SecretRef)
	c := credential.DM
	if err != nil || !c.replyReady() || c.Tenant != tenant || c.Provider != n.Provider {
		w.WriteHeader(403)
		return
	}
	in := domain.DirectReply{DestinationID: id, DestinationRevision: n.Revision, Provider: n.Provider, Tenant: tenant, Decisions: c.Replies.Decisions}
	now := time.Now()
	if h.Now != nil {
		now = h.Now()
	}
	text, challenge, ok := verifyEvent(c, r.Header, raw, now, &in)
	if !ok {
		w.WriteHeader(403)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if challenge != "" {
		json.NewEncoder(w).Encode(map[string]string{"challenge": challenge})
		return
	}
	if in.Provider.ValidRecipient(in.Sender) && in.EventID != "" && parseReply(&in, text) {
		if err = h.Store.ApplyDirectReply(ctx, in); err != nil {
			w.WriteHeader(503)
			return
		}
	}
	io.WriteString(w, "{}")
}

func fresh(s string, now time.Time, ms bool) bool {
	t, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return false
	}
	at := time.Unix(t, 0)
	if ms {
		at = time.UnixMilli(t)
	}
	diff := now.Sub(at)
	return diff >= -5*time.Minute && diff <= 5*time.Minute
}
func equal(a, b string) bool { return a != "" && hmac.Equal([]byte(a), []byte(b)) }

// Ignore edits, bots and group events. Never trust subject IDs in message text.
func verifyEvent(c *DirectCredential, h http.Header, raw []byte, now time.Time, in *domain.DirectReply) (text, challenge string, ok bool) {
	cfg := c.Replies
	switch c.Provider {
	case domain.NotificationSlackDM:
		ts := h.Get("X-Slack-Request-Timestamp")
		sig := "v0=" + hmacHex([]byte(cfg.SigningSecret), append([]byte("v0:"+ts+":"), raw...))
		if !fresh(ts, now, false) || !equal(sig, h.Get("X-Slack-Signature")) {
			return
		}
		var ev struct {
			Type, Challenge string
			App             string `json:"api_app_id"`
			Team            string `json:"team_id"`
			ID              string `json:"event_id"`
			Event           struct {
				Type, Subtype, Channel, User, Text string
				ChannelType                        string `json:"channel_type"`
				Bot                                string `json:"bot_id"`
				App                                string `json:"app_id"`
			}
		}
		if json.Unmarshal(raw, &ev) != nil {
			return
		}
		if ev.Type == "url_verification" {
			return "", ev.Challenge, true
		}
		if ev.Team != cfg.Workspace || ev.App != c.AppID {
			return
		}
		m := ev.Event
		if ev.Type != "event_callback" || m.Type != "message" || m.ChannelType != "im" || !strings.HasPrefix(m.Channel, "D") || m.Subtype != "" || m.Bot != "" || m.App != "" {
			return "", "", true
		}
		in.Sender, in.EventID = m.User, ev.ID
		return m.Text, "", true
	case domain.NotificationFeishuDM:
		ts, nonce := h.Get("X-Lark-Request-Timestamp"), h.Get("X-Lark-Request-Nonce")
		sum := sha256.Sum256(append([]byte(ts+nonce+cfg.EncryptKey), raw...))
		if nonce == "" || !fresh(ts, now, false) || !equal(hex.EncodeToString(sum[:]), h.Get("X-Lark-Signature")) {
			return
		}
		decrypted := decryptFeishu(cfg.EncryptKey, raw)
		var ev struct {
			Type, Token, Challenge, Schema string
			Header                         struct {
				ID     string `json:"event_id"`
				Type   string `json:"event_type"`
				App    string `json:"app_id"`
				Tenant string `json:"tenant_key"`
				Token  string
			}
			Event struct {
				Sender struct {
					Type string `json:"sender_type"`
					ID   struct {
						Open string `json:"open_id"`
					} `json:"sender_id"`
				}
				Message struct {
					Chat    string `json:"chat_type"`
					Type    string `json:"message_type"`
					Content string
				}
			}
		}
		if json.Unmarshal(decrypted, &ev) != nil {
			return
		}
		if ev.Type == "url_verification" && equal(ev.Token, cfg.VerificationToken) {
			return "", ev.Challenge, true
		}
		if ev.Schema != "2.0" || ev.Header.App != c.AppID || ev.Header.Tenant != cfg.Workspace || !equal(ev.Header.Token, cfg.VerificationToken) {
			return
		}
		m := ev.Event.Message
		if ev.Header.Type != "im.message.receive_v1" || ev.Event.Sender.Type != "user" || m.Chat != "p2p" || m.Type != "text" {
			return "", "", true
		}
		var body struct{ Text string }
		if json.Unmarshal([]byte(m.Content), &body) != nil {
			return
		}
		in.Sender, in.EventID = ev.Event.Sender.ID.Open, ev.Header.ID
		return body.Text, "", true
	case domain.NotificationDingTalkDM:
		ts := h.Get("timestamp")
		sig := hmacBase64([]byte(c.AppSecret), []byte(ts+"\n"+c.AppSecret))
		if !fresh(ts, now, true) || !equal(sig, h.Get("sign")) {
			return
		}
		var ev struct {
			MsgID, MsgType, ConversationType, SenderStaffID, SenderCorpID, ChatbotCorpID, RobotCode string
			Text                                                                                    struct{ Content string }
		}
		if json.Unmarshal(raw, &ev) != nil || ev.SenderCorpID != cfg.Workspace || ev.ChatbotCorpID != cfg.Workspace || (ev.RobotCode != "" && ev.RobotCode != c.RobotCode) {
			return
		}
		if ev.ConversationType != "1" || ev.MsgType != "text" {
			return "", "", true
		}
		in.Sender, in.EventID = ev.SenderStaffID, ev.MsgID
		return ev.Text.Content, "", true
	}
	return
}

func decryptFeishu(secret string, raw []byte) []byte {
	var wrapped struct{ Encrypt string }
	if json.Unmarshal(raw, &wrapped) != nil {
		return nil
	}
	data, err := base64.StdEncoding.DecodeString(wrapped.Encrypt)
	if err != nil || len(data) < 2*aes.BlockSize || len(data)%aes.BlockSize != 0 {
		return nil
	}
	key := sha256.Sum256([]byte(secret))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil
	}
	plain := data[aes.BlockSize:]
	cipher.NewCBCDecrypter(block, data[:aes.BlockSize]).CryptBlocks(plain, plain)
	pad := int(plain[len(plain)-1])
	if pad == 0 || pad > aes.BlockSize || !bytes.Equal(plain[len(plain)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
		return nil
	}
	return plain[:len(plain)-pad]
}
