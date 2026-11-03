package telegram

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
)

// picture makes an encoded image of a size.
func picture(t *testing.T, width, height int, asPNG bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for x := 0; x < width; x++ {
		img.Set(x, 0, color.RGBA{R: uint8(x), A: 255})
	}
	var out bytes.Buffer
	var err error
	if asPNG {
		err = png.Encode(&out, img)
	} else {
		err = jpeg.Encode(&out, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// mediaClient is an account whose chat holds one message with the given media, and whose
// downloads answer with the given bytes.
type fetched struct {
	locations []tg.InputFileLocationClass
	limits    []int
}

func mediaClient(t *testing.T, media tg.MessageMediaClass, data []byte, over bool, fail error) (*UserClient, *fetched) {
	t.Helper()
	message := &tg.Message{ID: 55, Date: 1, PeerID: &tg.PeerChannel{ChannelID: 1111111111}}
	if media != nil {
		message.SetMedia(media)
	}
	client := wired(t, &fakeInvoker{t: t, byID: []tg.MessageClass{message}})

	record := &fetched{}
	client.fetchFile = func(_ context.Context, location tg.InputFileLocationClass, limit int) ([]byte, bool, error) {
		record.locations = append(record.locations, location)
		record.limits = append(record.limits, limit)
		return data, over, fail
	}
	return client, record
}

func documentMedia(mime string, size int64, attributes ...tg.DocumentAttributeClass) *tg.MessageMediaDocument {
	return &tg.MessageMediaDocument{Document: &tg.Document{ID: 9, AccessHash: 1, MimeType: mime, Size: size, Attributes: attributes}}
}

// A photo comes in the largest size that fits on a screen, not the largest there is.
func TestMediaOfAPhoto(t *testing.T) {
	photo := &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 7, AccessHash: 1, Sizes: []tg.PhotoSizeClass{
		&tg.PhotoSize{Type: "m", W: 320, H: 240},
		&tg.PhotoSize{Type: "y", W: 1280, H: 960},
		&tg.PhotoSize{Type: "w", W: 2560, H: 1920},
	}}}
	client, record := mediaClient(t, photo, picture(t, 1280, 960, false), false, nil)

	content, err := client.Media(context.Background(), ChannelChatID(1111111111), 55)
	if err != nil {
		t.Fatalf("Media: %v", err)
	}
	if content.Kind != MediaImage || content.MimeType != "image/jpeg" || content.Width != 1280 || content.Scaled {
		t.Errorf("the photo came as %+v", content)
	}
	if location := record.locations[0].(*tg.InputPhotoFileLocation); location.ThumbSize != "y" {
		t.Errorf("the size asked for is %q", location.ThumbSize)
	}
	if content.Attachment.Width != 2560 || content.Attachment.Kind != KindPhoto {
		t.Errorf("the attachment says %+v", content.Attachment)
	}
}

// A photo whose every size is too big comes in the smallest, made smaller.
func TestMediaOfAHugePhoto(t *testing.T) {
	photo := &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 7, Sizes: []tg.PhotoSizeClass{
		&tg.PhotoSizeProgressive{Type: "w", W: 3200, H: 100, Sizes: []int{10, 20}},
	}}}
	client, _ := mediaClient(t, photo, picture(t, 3200, 100, false), false, nil)

	content, err := client.Media(context.Background(), ChannelChatID(1111111111), 55)
	if err != nil {
		t.Fatal(err)
	}
	if !content.Scaled || content.Width != imageMaxSide || content.Height != 50 {
		t.Errorf("the photo came as %dx%d, scaled %v", content.Width, content.Height, content.Scaled)
	}
}

func TestMediaOfImageFiles(t *testing.T) {
	// A large screenshot sent as a file is made smaller.
	big := documentMedia("image/png", 1000, &tg.DocumentAttributeImageSize{W: 3000, H: 200}, &tg.DocumentAttributeFilename{FileName: "docs.png"})
	client, _ := mediaClient(t, big, picture(t, 3000, 200, true), false, nil)
	content, err := client.Media(context.Background(), ChannelChatID(1111111111), 55)
	if err != nil {
		t.Fatal(err)
	}
	if !content.Scaled || content.MimeType != "image/jpeg" || content.Width != imageMaxSide || content.Attachment.FileName != "docs.png" {
		t.Errorf("a large screenshot came as %+v", content)
	}
	if decoded, _, err := image.Decode(bytes.NewReader(content.Data)); err != nil || decoded.Bounds().Dx() != imageMaxSide {
		t.Errorf("the smaller picture does not read back: %v", err)
	}

	// A small one comes as it is.
	small := documentMedia("image/png", 100, &tg.DocumentAttributeImageSize{W: 300, H: 200})
	client, _ = mediaClient(t, small, picture(t, 300, 200, true), false, nil)
	if content, _ := client.Media(context.Background(), ChannelChatID(1111111111), 55); content.Scaled || content.MimeType != "image/png" {
		t.Errorf("a small image came as %+v", content)
	}

	// A format the standard library cannot read passes when small, and is refused when big.
	webp := documentMedia("image/webp", 100, &tg.DocumentAttributeImageSize{W: 3000, H: 3000})
	client, _ = mediaClient(t, webp, []byte("RIFF....WEBP"), false, nil)
	if content, err := client.Media(context.Background(), ChannelChatID(1111111111), 55); err != nil || content.Scaled {
		t.Errorf("a small webp: (%+v, %v)", content, err)
	}
	client, _ = mediaClient(t, webp, make([]byte, imageRecodeBytes+1), false, nil)
	if _, err := client.Media(context.Background(), ChannelChatID(1111111111), 55); err == nil || !strings.Contains(err.Error(), "cannot make smaller") {
		t.Errorf("a big webp: %v", err)
	}

	tooBig := documentMedia("image/png", mediaMaxBytes+1)
	client, _ = mediaClient(t, tooBig, nil, false, nil)
	if _, err := client.Media(context.Background(), ChannelChatID(1111111111), 55); err == nil || !strings.Contains(err.Error(), "MB") {
		t.Errorf("an image over the cap: %v", err)
	}
	client, _ = mediaClient(t, small, nil, true, nil)
	if _, err := client.Media(context.Background(), ChannelChatID(1111111111), 55); err == nil {
		t.Error("an image that went past the cap was handed over")
	}
}

func TestMediaOfTextAndPDF(t *testing.T) {
	text := documentMedia("text/csv; charset=utf-8", 10, &tg.DocumentAttributeFilename{FileName: "list.csv"})
	client, record := mediaClient(t, text, []byte("a,b\n1,2\n"), true, nil)
	content, err := client.Media(context.Background(), ChannelChatID(1111111111), 55)
	if err != nil || content.Kind != MediaText || !content.Truncated || content.MimeType != "text/csv" {
		t.Errorf("a text file came as (%+v, %v)", content, err)
	}
	if record.limits[0] != textMaxBytes {
		t.Errorf("a text was read up to %d bytes", record.limits[0])
	}

	pdf := documentMedia("application/pdf", 2000, &tg.DocumentAttributeFilename{FileName: "statement.pdf"})
	file := "%PDF-1.4\n1 0 obj\n<< /Type /Page /Contents 2 0 R >>\nendobj\n" +
		"2 0 obj\n<< /Length 30 >>\nstream\nBT (Izvod racuna) Tj ET\nendstream\nendobj\n"
	client, record = mediaClient(t, pdf, []byte(file), false, nil)
	content, err = client.Media(context.Background(), ChannelChatID(1111111111), 55)
	if err != nil || content.Kind != MediaPDF || content.Text != "Izvod racuna" || content.Pages != 1 ||
		!strings.Contains(content.TextNote, "text extracted") {
		t.Errorf("a PDF came as (%+v, %v)", content, err)
	}
	if record.limits[0] != pdfMaxBytes {
		t.Errorf("a PDF was read up to %d bytes", record.limits[0])
	}

	// A PDF past the embedding size is still read for its text, up to the larger cap.
	client, _ = mediaClient(t, documentMedia("application/pdf", MediaEmbedBytes+1), []byte("not a pdf"), false, nil)
	if content, err := client.Media(context.Background(), ChannelChatID(1111111111), 55); err != nil ||
		!strings.Contains(content.TextNote, "not a PDF") {
		t.Errorf("a large PDF: (%+v, %v)", content, err)
	}

	for name, media := range map[string]tg.MessageMediaClass{
		"a PDF over the cap": documentMedia("application/pdf", pdfMaxBytes+1),
	} {
		client, _ = mediaClient(t, media, nil, false, nil)
		if _, err := client.Media(context.Background(), ChannelChatID(1111111111), 55); err == nil {
			t.Errorf("%s was handed over", name)
		}
	}
	client, _ = mediaClient(t, pdf, nil, true, nil)
	if _, err := client.Media(context.Background(), ChannelChatID(1111111111), 55); err == nil {
		t.Error("a PDF past the cap was handed over")
	}
}

// What cannot be shown is refused with what is known about it.
func TestMediaRefusals(t *testing.T) {
	video := documentMedia("video/mp4", 5<<20, &tg.DocumentAttributeVideo{W: 1920, H: 1080, Duration: 12.5},
		&tg.DocumentAttributeFilename{FileName: "clip.mp4"})
	client, _ := mediaClient(t, video, nil, false, nil)
	_, err := client.Media(context.Background(), ChannelChatID(1111111111), 55)
	if err == nil || !strings.Contains(err.Error(), "kind video") || !strings.Contains(err.Error(), "clip.mp4") {
		t.Errorf("a video: %v", err)
	}

	for name, media := range map[string]tg.MessageMediaClass{
		"a place":            &tg.MessageMediaGeo{},
		"no attachment":      nil,
		"a document gone":    &tg.MessageMediaDocument{},
		"a photo gone":       &tg.MessageMediaPhoto{},
		"a photo with sizes": &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 1}},
	} {
		client, _ := mediaClient(t, media, nil, false, nil)
		if _, err := client.Media(context.Background(), ChannelChatID(1111111111), 55); err == nil {
			t.Errorf("%s: handed over", name)
		}
	}

	// A download that fails says so, whatever the kind.
	for name, media := range map[string]tg.MessageMediaClass{
		"photo": &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 7, Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "m", W: 10, H: 10}}}},
		"image": documentMedia("image/png", 10),
		"text":  documentMedia("text/plain", 10),
		"pdf":   documentMedia("application/pdf", 10),
	} {
		client, _ := mediaClient(t, media, nil, false, errDown)
		if _, err := client.Media(context.Background(), ChannelChatID(1111111111), 55); !errors.Is(err, errDown) {
			t.Errorf("a failed %s download: %v", name, err)
		}
	}

	if _, err := broken(testClient()).Media(context.Background(), 1, 1); !errors.Is(err, errDown) {
		t.Errorf("a broken account: %v", err)
	}
	empty := wired(t, &fakeInvoker{t: t})
	if _, err := empty.Media(context.Background(), ChannelChatID(1111111111), 55); err == nil {
		t.Error("a missing message was found")
	}
	if _, err := ready(testClient()).Media(context.Background(), ChannelChatID(42), 1); err == nil {
		t.Error("an unknown chat was read")
	}
	failing := wired(t, &fakeInvoker{t: t})
	failing.raw = tg.NewClient(InvokerFunc(func(context.Context, bin.Encoder, bin.Decoder) error { return errDown }))
	if _, err := failing.Media(context.Background(), ChannelChatID(1111111111), 55); !errors.Is(err, errDown) {
		t.Errorf("a failed read of the message: %v", err)
	}
}

func TestTheAttachmentSaysWhatItIs(t *testing.T) {
	attachment, _ := ConvertMedia(documentMedia("audio/ogg", 100, &tg.DocumentAttributeAudio{Voice: true, Duration: 7}))
	if attachment.Kind != KindVoice || attachment.Duration != 7 {
		t.Errorf("a voice note: %+v", attachment)
	}
	attachment, _ = ConvertMedia(&tg.MessageMediaPhoto{Photo: &tg.Photo{Sizes: []tg.PhotoSizeClass{
		&tg.PhotoSize{Type: "x", W: 800, H: 600, Size: 5000},
		&tg.PhotoSizeProgressive{Type: "y", W: 1280, H: 960, Sizes: []int{100, 9000}},
	}}})
	if attachment.Width != 1280 || attachment.Size != 9000 || attachment.MimeType != "image/jpeg" {
		t.Errorf("a photo: %+v", attachment)
	}
}

func TestPDFTextNeverFailsTheCall(t *testing.T) {
	if text, pages, note := pdfText([]byte("%PDF-1.4 /Encrypt")); text != "" || pages != 0 || !strings.Contains(note, "encrypted") {
		t.Errorf("an encrypted PDF: %q %d %q", text, pages, note)
	}
}

func TestCapWriterAndScaling(t *testing.T) {
	writer := &capWriter{max: 3}
	if n, err := writer.Write([]byte("ab")); n != 2 || err != nil {
		t.Errorf("a write under the cap: %d %v", n, err)
	}
	if n, err := writer.Write([]byte("cd")); n != 1 || !errors.Is(err, errCapped) || writer.data.String() != "abc" {
		t.Errorf("a write over the cap: %d %v %q", n, err, writer.data.String())
	}

	if got := scaleDown(image.NewRGBA(image.Rect(0, 0, 0, 0)), 10).Bounds(); got.Dx() != 0 {
		t.Errorf("an empty image scaled to %v", got)
	}
	if got := scaleDown(image.NewRGBA(image.Rect(0, 0, 5, 3)), 10).Bounds(); got.Dx() != 5 || got.Dy() != 3 {
		t.Errorf("a small image scaled to %v", got)
	}
	if _, ok := photoSizeFor([]tg.PhotoSizeClass{&tg.PhotoStrippedSize{}}, 10); ok {
		t.Error("a photo without real sizes has one")
	}
}
