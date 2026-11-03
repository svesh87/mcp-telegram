package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// An attachment comes back as content of its own kind, with a text block that says what it
// is, and nothing is written to disk.
func TestMediaContentBlocks(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}

	cases := []struct {
		name  string
		media telegram.MediaContent
		check func(t *testing.T, result *mcp.CallToolResult)
	}{
		{"an image", telegram.MediaContent{Kind: telegram.MediaImage, MimeType: "image/jpeg", Data: []byte("jpeg")},
			func(t *testing.T, result *mcp.CallToolResult) {
				image, ok := result.Content[1].(mcp.ImageContent)
				if !ok || image.MIMEType != "image/jpeg" || image.Data != "anBlZw==" {
					t.Errorf("the image block is %+v", result.Content[1])
				}
			}},
		{"a text", telegram.MediaContent{Kind: telegram.MediaText, MimeType: "text/csv", Data: []byte("a,b"), Truncated: true},
			func(t *testing.T, result *mcp.CallToolResult) {
				text, ok := result.Content[1].(mcp.TextContent)
				if !ok || !strings.HasPrefix(text.Text, "a,b") || !strings.Contains(text.Text, "truncated") {
					t.Errorf("the text block is %+v", result.Content[1])
				}
			}},
		{"a PDF", telegram.MediaContent{Kind: telegram.MediaPDF, MimeType: "application/pdf", Data: []byte("%PDF")},
			func(t *testing.T, result *mcp.CallToolResult) {
				resource, ok := result.Content[2].(mcp.EmbeddedResource)
				if !ok {
					t.Fatalf("the PDF block is %T", result.Content[2])
				}
				blob, ok := resource.Resource.(mcp.BlobResourceContents)
				if !ok || blob.MIMEType != "application/pdf" || blob.Blob != "JVBERg==" {
					t.Errorf("the PDF is %+v", resource.Resource)
				}
				if !strings.Contains(result.Content[1].(mcp.TextContent).Text, "PDF") {
					t.Error("the text does not say it is a PDF")
				}
			}},
	}

	for _, c := range cases {
		userOf(opts).media = c.media
		result, err := r.userMedia(context.Background(), request(map[string]any{"chat_id": "-1001111111111", "message_id": float64(55)}))
		if err != nil || result.IsError {
			t.Fatalf("%s: %v %s", c.name, err, textOf(t, result))
		}
		if about := textOf(t, result); !strings.Contains(about, `"message_id":55`) || !strings.Contains(about, `"kind":"`+c.media.Kind+`"`) {
			t.Errorf("%s: the description is %s", c.name, about)
		}
		c.check(t, result)
	}

	// The message can come from a link.
	userOf(opts).media = telegram.MediaContent{Kind: telegram.MediaImage, MimeType: "image/png", Data: []byte("p")}
	if result, _ := r.userMedia(context.Background(), request(map[string]any{"chat_id": "https://t.me/accounting/8/77"})); result.IsError ||
		userOf(opts).mediaOf != 77 {
		t.Errorf("a link to the message read message %d", userOf(opts).mediaOf)
	}
}

func TestMediaRefusals(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}

	for name, args := range map[string]map[string]any{
		"no message":            {"chat_id": "-1001111111111"},
		"a chat nobody allowed": {"chat_id": "-1003333333333", "message_id": float64(1)},
		"a bad link":            {"chat_id": "https://example.com", "message_id": float64(1)},
	} {
		if result, err := r.userMedia(context.Background(), request(args)); err != nil || !result.IsError {
			t.Errorf("%s: answered", name)
		}
	}
	if result, _ := r.userMedia(context.Background(), bare(map[string]any{"chat_id": "-1001111111111", "message_id": float64(1)})); !result.IsError {
		t.Error("no account: answered")
	}

	userOf(opts).err = errors.New("this attachment cannot be shown (kind video)")
	if result, _ := r.userMedia(context.Background(), request(map[string]any{"chat_id": "-1001111111111", "message_id": float64(1)})); !result.IsError ||
		!strings.Contains(textOf(t, result), "kind video") {
		t.Error("a refusal is not passed on")
	}

	if !contains(registeredTools(t, testOptions(t, testLists())), "telegram_user_media") {
		t.Error("the media tool is not registered")
	}
}
