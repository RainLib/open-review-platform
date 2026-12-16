package notification

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

type replyRecorder struct {
	app     domain.NotificationDestination
	replies []domain.DirectReply
}

func (s *replyRecorder) ReplyDestination(context.Context, uuid.UUID) (domain.NotificationDestination, string, error) {
	return s.app, "lab", nil
}
func (s *replyRecorder) ApplyDirectReply(_ context.Context, r domain.DirectReply) error {
	s.replies = append(s.replies, r)
	return nil
}

func TestDMIngress(t *testing.T) {
	for _, provider := range []domain.NotificationProvider{"slack_dm", "feishu_dm", "dingtalk_dm"} {
		t.Run(string(provider), func(t *testing.T) {
			now := time.Unix(1800000000, 0)
			db := &replyRecorder{app: domain.NotificationDestination{ID: uuid.New(), Provider: provider, Revision: 4}}
			c := &DirectCredential{Tenant: "lab", Provider: provider, AppID: "A1", RobotCode: "bot", AppSecret: "fixture", Replies: &ReplyConfig{SigningSecret: "local", EncryptKey: "fixture", VerificationToken: "verify", Workspace: "org"}}
			handler := ReplyHandler{Store: db, Resolver: fixedResolver{Credential{DM: c}}, Now: func() time.Time { return now }}.Routes()
			request := func(group, invalid bool, age time.Duration) int {
				var raw string
				h := http.Header{}
				stamp := now.Add(-age)
				ts := fmt.Sprint(stamp.Unix())
				switch provider {
				case "slack_dm":
					raw = `{"type":"event_callback","team_id":"org","api_app_id":"A1","event_id":"E","event":{"channel_type":"im","channel":"D22","text":"补充 abc123456789 keep this","user":"U00000001","type":"message"}}`
					if group {
						raw = strings.Replace(raw, `"im"`, `"channel"`, 1)
					}
					h.Set("X-Slack-Request-Timestamp", ts)
					h.Set("X-Slack-Signature", "v0="+hmacHex([]byte("local"), []byte("v0:"+ts+":"+raw)))
				case "feishu_dm":
					data := `{"schema":"2.0","header":{"event_id":"E","event_type":"im.message.receive_v1","app_id":"A1","tenant_key":"org","token":"verify"},"event":{"sender":{"sender_type":"user","sender_id":{"open_id":"ou_example123"}},"message":{"chat_type":"p2p","message_type":"text","content":"{\"text\":\"补充 abc123456789 keep this\"}"}}}`
					if group {
						data = strings.Replace(data, "p2p", "group", 1)
					}
					key := sha256.Sum256([]byte("fixture"))
					block, _ := aes.NewCipher(key[:])
					pad := aes.BlockSize - len(data)%aes.BlockSize
					padded := append([]byte(data), bytes.Repeat([]byte{byte(pad)}, pad)...)
					iv := bytes.Repeat([]byte{4}, aes.BlockSize)
					cipher.NewCBCEncrypter(block, iv).CryptBlocks(padded, padded)
					b, _ := json.Marshal(map[string]string{"encrypt": base64.StdEncoding.EncodeToString(append(iv, padded...))})
					raw = string(b)
					digest := sha256.Sum256([]byte(ts + "nonce" + "fixture" + raw))
					h.Set("X-Lark-Request-Nonce", "nonce")
					h.Set("X-Lark-Request-Timestamp", ts)
					h.Set("X-Lark-Signature", hex.EncodeToString(digest[:]))
				case "dingtalk_dm":
					raw = `{"senderStaffId":"user01","robotCode":"bot","senderCorpId":"org","chatbotCorpId":"org","conversationType":"1","msgtype":"text","msgId":"E","text":{"content":"补充 abc123456789 keep this"}}`
					if group {
						raw = strings.Replace(raw, `"1"`, `"2"`, 1)
					}
					ts = fmt.Sprint(stamp.UnixMilli())
					h.Set("timestamp", ts)
					h.Set("sign", hmacBase64([]byte("fixture"), []byte(ts+"\nfixture")))
				}
				if invalid {
					h = http.Header{}
				}
				r := httptest.NewRequest("POST", "/v1/dm/"+db.app.ID.String(), strings.NewReader(raw))
				r.Header = h
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, r)
				return rec.Code
			}
			if request(false, true, 0) != 403 || request(false, false, 6*time.Minute) != 403 || request(true, false, 0) != 200 || len(db.replies) != 0 {
				t.Fatal("invalid callback accepted")
			}
			c.Replies.Workspace = "other"
			if request(false, false, 0) != 403 {
				t.Fatal("wrong workspace")
			}
			c.Replies.Workspace = "org"
			if got := request(false, false, 0); got != 200 || len(db.replies) != 1 {
				t.Fatal(got, len(db.replies))
			}
			r := db.replies[0]
			if r.EventID != "E" || r.DestinationRevision != 4 || r.Code != "ABC123456789" || r.Command != "note" || r.Text != "keep this" || r.Decisions {
				t.Fatal("invalid normalized reply")
			}
		})
	}
}
