package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/homebrew-gh/timestamp/internal/outbound"
)

// Fixed opaque user-facing error per SCHEMA.md §10.4.
const DeliveryFailedMessage = "delivery failed"

var (
	// Allowed vendor-fixed shoutrrr services (SCHEMA.md §10.4).
	vendorShoutrrrSchemes = map[string]bool{
		"telegram": true,
		"discord":  true,
		"pushover": true,
		"slack":    true,
	}
	// HTTP-delivered schemes routed through internal/outbound user-URL client.
	outboundShoutrrrSchemes = map[string]bool{
		"ntfy":   true,
		"gotify": true,
		"matrix": true,
	}
)

// ChannelConfig stores the decrypted channel configuration JSON inside notification_channels.config_json.
type ChannelConfig struct {
	URL     string `json:"url,omitempty"`
	Address string `json:"address,omitempty"`
	Pubkey  string `json:"pubkey,omitempty"`
}

// ValidateChannel rejects disallowed kinds or shoutrrr schemes at add/update time (SCHEMA.md §10.4 -> 400).
func ValidateChannel(kind string, cfg ChannelConfig) error {
	switch kind {
	case "email":
		addr := strings.ToLower(strings.TrimSpace(cfg.Address))
		if addr == "" || !strings.Contains(addr, "@") || strings.ContainsAny(addr, " \t\r\n") {
			return errors.New("valid email address is required")
		}
		return nil
	case "webhook":
		u, err := url.Parse(strings.TrimSpace(cfg.URL))
		if err != nil || u.Host == "" {
			return errors.New("valid webhook URL is required")
		}
		sc := strings.ToLower(u.Scheme)
		if sc != "http" && sc != "https" {
			return errors.New("webhook scheme must be http or https")
		}
		if sc == "http" && u.User != nil {
			return errors.New("webhook credentials require https")
		}
		return nil
	case "shoutrrr":
		u, err := url.Parse(strings.TrimSpace(cfg.URL))
		if err != nil || u.Scheme == "" {
			return errors.New("valid notification URL is required")
		}
		sc := strings.ToLower(u.Scheme)
		if !vendorShoutrrrSchemes[sc] && !outboundShoutrrrSchemes[sc] {
			return fmt.Errorf("unsupported notification scheme %q", sc)
		}
		if u.Host == "" {
			return errors.New("notification URL host is required")
		}
		if sc == "gotify" && strings.EqualFold(u.Query().Get("scheme"), "http") {
			tok := u.Query().Get("token")
			if tok == "" {
				tok = strings.TrimPrefix(u.Path, "/")
			}
			if tok != "" {
				return errors.New("gotify credentials require https")
			}
		}
		if sc == "matrix" && strings.EqualFold(u.Query().Get("scheme"), "http") && u.User != nil {
			return errors.New("matrix credentials require https")
		}
		return nil
	case "nostr_dm":
		pk := strings.TrimSpace(cfg.Pubkey)
		if pk == "" {
			pk = strings.TrimSpace(cfg.Address)
		}
		if pk == "" {
			return errors.New("nostr recipient is required")
		}
		return nil
	default:
		return fmt.Errorf("unsupported notification channel kind %q", kind)
	}
}

func escapePathSegments(p string) string {
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, seg := range parts {
		parts[i] = url.PathEscape(seg)
	}
	return strings.Join(parts, "/")
}

// DeliverHTTP sends a webhook or outbound-backed shoutrrr notification (ntfy/gotify/matrix/vendor)
// via the user-supplied SSRF-protected outbound client. Upstream errors are returned for server logging;
// callers MUST only expose DeliveryFailedMessage to users.
func DeliverHTTP(ctx context.Context, client *http.Client, kind string, cfg ChannelConfig, subject, body string) error {
	switch kind {
	case "webhook":
		u, err := url.Parse(strings.TrimSpace(cfg.URL))
		if err != nil {
			return err
		}
		if strings.EqualFold(u.Scheme, "http") && u.User != nil {
			return errors.New("webhook credentials require https")
		}
		payload, _ := json.Marshal(map[string]string{"subject": subject, "body": body})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(cfg.URL), bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		return doOutboundNotification(client, req)
	case "shoutrrr":
		u, err := url.Parse(strings.TrimSpace(cfg.URL))
		if err != nil {
			return err
		}
		sc := strings.ToLower(u.Scheme)
		switch sc {
		case "ntfy":
			scheme := "https"
			if strings.EqualFold(u.Query().Get("scheme"), "http") {
				scheme = "http"
			}
			topic := strings.TrimPrefix(u.Path, "/")
			if topic == "" {
				return errors.New("ntfy topic missing")
			}
			target := fmt.Sprintf("%s://%s/%s", scheme, u.Host, escapePathSegments(topic))
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(body))
			if err != nil {
				return err
			}
			if subject != "" {
				req.Header.Set("Title", subject)
			}
			return doOutboundNotification(client, req)
		case "gotify":
			scheme := "https"
			if strings.EqualFold(u.Query().Get("scheme"), "http") {
				scheme = "http"
			}
			token := u.Query().Get("token")
			if token == "" {
				token = strings.TrimPrefix(u.Path, "/")
			}
			if scheme == "http" && token != "" {
				return errors.New("gotify credentials require https")
			}
			target := fmt.Sprintf("%s://%s/message?token=%s", scheme, u.Host, url.QueryEscape(token))
			payload, _ := json.Marshal(map[string]any{"title": subject, "message": body, "priority": 5})
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			return doOutboundNotification(client, req)
		case "matrix":
			scheme := "https"
			if strings.EqualFold(u.Query().Get("scheme"), "http") {
				scheme = "http"
			}
			if scheme == "http" && u.User != nil {
				return errors.New("matrix credentials require https")
			}
			room := strings.TrimPrefix(u.Path, "/")
			target := fmt.Sprintf("%s://%s/_matrix/client/v3/rooms/%s/send/m.room.message", scheme, u.Host, url.PathEscape(room))
			payload, _ := json.Marshal(map[string]any{"msgtype": "m.text", "body": subject + "\n" + body})
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			if pw, has := u.User.Password(); has && pw != "" {
				req.Header.Set("Authorization", "Bearer "+pw)
			}
			return doOutboundNotification(client, req)
		case "telegram", "discord", "pushover", "slack":
			req, err := buildVendorShoutrrrRequest(ctx, sc, u, subject, body)
			if err != nil {
				return err
			}
			return doOutboundNotification(client, req)
		default:
			return fmt.Errorf("unsupported scheme %q", sc)
		}
	default:
		return fmt.Errorf("kind %q does not use HTTP delivery", kind)
	}
}

func buildVendorShoutrrrRequest(ctx context.Context, sc string, u *url.URL, subject, body string) (*http.Request, error) {
	msg := body
	if subject != "" {
		msg = subject + "\n" + body
	}
	switch sc {
	case "telegram":
		// telegram://token@telegram?chats=id
		token := u.User.Username() + ":" + u.Host
		if pw, ok := u.User.Password(); ok && pw != "" {
			token = u.User.Username() + ":" + pw
		}
		chat := u.Query().Get("chats")
		payload, _ := json.Marshal(map[string]any{"chat_id": chat, "text": msg})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", url.PathEscape(token)), bytes.NewReader(payload))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return req, err
	case "discord":
		// discord://token@id
		token := u.User.Username()
		webhookID := u.Host
		payload, _ := json.Marshal(map[string]any{"content": msg})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("https://discord.com/api/webhooks/%s/%s", url.PathEscape(webhookID), url.PathEscape(token)), bytes.NewReader(payload))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return req, err
	case "pushover":
		token := u.User.Username()
		user := u.Host
		form := url.Values{"token": {token}, "user": {user}, "message": {msg}, "title": {subject}}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.pushover.net/1/messages.json", strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		return req, err
	case "slack":
		pathParts := strings.TrimPrefix(u.Path, "/")
		target := fmt.Sprintf("https://hooks.slack.com/services/%s", escapePathSegments(pathParts))
		payload, _ := json.Marshal(map[string]any{"text": msg})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return req, err
	default:
		return nil, fmt.Errorf("unsupported vendor %q", sc)
	}
}

func doOutboundNotification(client *http.Client, req *http.Request) error {
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = outbound.ReadBodyLimited(resp.Body, outbound.MaxBodyNotificationBytes)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}
