package telegram

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"strings"

	// Decoders for what screenshots and scans come as; webp is not in the standard library,
	// and a webp too big to pass on as it is gets refused.
	_ "image/gif"
	_ "image/png"

	"github.com/gotd/td/telegram/query"
	"github.com/gotd/td/tg"

	"github.com/svesh87/mcp-telegram/internal/pdftext"
)

// An agent reading a chat sometimes needs to look at what is attached: a screenshot of a
// bank's document list, a PDF from a lawyer. Media hands the content over in a form the
// agent can read directly, rather than as a file on the server's disk: images as images,
// text as text, a PDF as a PDF. Other kinds are refused with what is known about them.

// Media limits. A picture is made small enough for a model to look at, not to print.
const (
	mediaMaxBytes    = 10 << 20
	textMaxBytes     = 200 << 10
	imageMaxSide     = 1600
	imageRecodeBytes = 5 << 20
	imageRecodeSide  = 2000
	imageQuality     = 85
	// A PDF is downloaded up to pdfMaxBytes to pull its text out, and handed over whole
	// only up to MediaEmbedBytes.
	pdfMaxBytes     = 25 << 20
	MediaEmbedBytes = 10 << 20
)

// Media kinds as handed over.
const (
	MediaImage = "image"
	MediaText  = "text"
	MediaPDF   = "pdf"
)

// MediaContent is one attachment's content.
type MediaContent struct {
	Attachment Attachment `json:"attachment"`
	Kind       string     `json:"kind"`
	MimeType   string     `json:"mime_type"`
	Data       []byte     `json:"-"`
	// Truncated says a text was cut at the cap; Scaled says an image was made smaller.
	Truncated bool `json:"truncated,omitempty"`
	Scaled    bool `json:"scaled,omitempty"`
	Width     int  `json:"width,omitempty"`
	Height    int  `json:"height,omitempty"`
	// Text is what a PDF says, as far as its text can be pulled out; TextNote says how that
	// went, and Pages how many pages it has.
	Text     string `json:"-"`
	TextNote string `json:"text_note,omitempty"`
	Pages    int    `json:"pages,omitempty"`
}

// errCapped stops a download that grows past its cap.
var errCapped = errors.New("the file is larger than the cap")

// capWriter keeps at most max bytes and refuses the rest.
type capWriter struct {
	max  int
	data bytes.Buffer
}

func (w *capWriter) Write(p []byte) (int, error) {
	room := w.max - w.data.Len()
	if len(p) > room {
		w.data.Write(p[:max(room, 0)])
		return max(room, 0), errCapped
	}
	return w.data.Write(p)
}

// fetch downloads a file into memory, at most limit bytes, through the account's own
// connection and so through its pacing and flood handling. The second result says the
// file went on past the limit.
func (u *UserClient) fetch(ctx context.Context, location tg.InputFileLocationClass, limit int) ([]byte, bool, error) {
	if u.fetchFile != nil {
		return u.fetchFile(ctx, location, limit)
	}

	u.mu.Lock()
	conn := u.conn
	u.mu.Unlock()

	out := &capWriter{max: limit}
	_, err := conn.Download(location).Stream(ctx, out)
	if errors.Is(err, errCapped) {
		return out.data.Bytes(), true, nil
	}
	if err != nil {
		return nil, false, err
	}
	return out.data.Bytes(), false, nil
}

// Media reads the attachment of one message.
func (u *UserClient) Media(ctx context.Context, chatID int64, messageID int) (MediaContent, error) {
	if err := u.Wait(ctx); err != nil {
		return MediaContent{}, err
	}

	peer, err := u.resolve(ctx, chatID)
	if err != nil {
		return MediaContent{}, err
	}

	raw, err := query.Messages(u.api()).GetMessages(ctx, peer, messageID)
	if err != nil {
		return MediaContent{}, fmt.Errorf("reading message %d of chat %d: %w", messageID, chatID, err)
	}
	if len(raw) == 0 {
		return MediaContent{}, fmt.Errorf("message %d is not in chat %d", messageID, chatID)
	}
	message, ok := raw[0].(*tg.Message)
	if !ok || message.Media == nil {
		return MediaContent{}, fmt.Errorf("message %d of chat %d carries no attachment", messageID, chatID)
	}

	attachment, _ := ConvertMedia(message.Media)
	content := MediaContent{Attachment: attachment}

	switch media := message.Media.(type) {
	case *tg.MessageMediaPhoto:
		return u.photoContent(ctx, media, content)
	case *tg.MessageMediaDocument:
		document, ok := media.Document.(*tg.Document)
		if !ok {
			return MediaContent{}, errors.New("the attached document is no longer available")
		}
		return u.documentContent(ctx, document, content)
	default:
		return MediaContent{}, refusal(attachment)
	}
}

// refusal says why an attachment is not handed over, with what is known about it.
func refusal(attachment Attachment) error {
	details := []string{"kind " + attachment.Kind}
	if attachment.MimeType != "" {
		details = append(details, "type "+attachment.MimeType)
	}
	if attachment.FileName != "" {
		details = append(details, "named "+attachment.FileName)
	}
	if attachment.Size > 0 {
		details = append(details, fmt.Sprintf("%d bytes", attachment.Size))
	}
	return fmt.Errorf("this attachment cannot be shown (%s): only pictures, text and PDF are handed over; "+
		"telegram_user_download saves anything else to disk when the server has a download directory",
		strings.Join(details, ", "))
}

// photoContent fetches the largest size of a photo that is not too big to look at.
func (u *UserClient) photoContent(ctx context.Context, media *tg.MessageMediaPhoto, content MediaContent) (MediaContent, error) {
	photo, ok := media.Photo.(*tg.Photo)
	if !ok {
		return MediaContent{}, errors.New("the attached photo is no longer available")
	}

	size, ok := photoSizeFor(photo.Sizes, imageMaxSide)
	if !ok {
		return MediaContent{}, errors.New("the attached photo has no size to download")
	}

	data, over, err := u.fetch(ctx, &tg.InputPhotoFileLocation{
		ID: photo.ID, AccessHash: photo.AccessHash, FileReference: photo.FileReference, ThumbSize: size.kind,
	}, mediaMaxBytes)
	if err != nil {
		return MediaContent{}, fmt.Errorf("downloading the photo: %w", err)
	}
	if over {
		return MediaContent{}, fmt.Errorf("the photo is larger than %d MB", mediaMaxBytes>>20)
	}

	content.Kind, content.MimeType, content.Data = MediaImage, "image/jpeg", data
	content.Width, content.Height = size.width, size.height
	if max(size.width, size.height) > imageMaxSide {
		return scaled(content)
	}
	return content, nil
}

// documentContent hands a document over by what it is.
func (u *UserClient) documentContent(ctx context.Context, document *tg.Document, content MediaContent) (MediaContent, error) {
	location := &tg.InputDocumentFileLocation{
		ID: document.ID, AccessHash: document.AccessHash, FileReference: document.FileReference,
	}
	mimeType := strings.ToLower(strings.TrimSpace(strings.Split(document.MimeType, ";")[0]))
	attachment := content.Attachment

	switch {
	case strings.HasPrefix(mimeType, "image/") && attachment.Kind == KindDocument:
		if document.Size > mediaMaxBytes {
			return MediaContent{}, fmt.Errorf("the image is %d MB, more than the %d MB a call takes",
				document.Size>>20, mediaMaxBytes>>20)
		}
		data, over, err := u.fetch(ctx, location, mediaMaxBytes)
		if err != nil {
			return MediaContent{}, fmt.Errorf("downloading the image: %w", err)
		}
		if over {
			return MediaContent{}, fmt.Errorf("the image is larger than %d MB", mediaMaxBytes>>20)
		}

		content.Kind, content.MimeType, content.Data = MediaImage, mimeType, data
		content.Width, content.Height = attachment.Width, attachment.Height
		if len(data) > imageRecodeBytes || max(attachment.Width, attachment.Height) > imageRecodeSide {
			return scaled(content)
		}
		return content, nil

	case strings.HasPrefix(mimeType, "text/") || mimeType == "application/json" || mimeType == "application/csv" ||
		mimeType == "application/xml":
		data, over, err := u.fetch(ctx, location, textMaxBytes)
		if err != nil {
			return MediaContent{}, fmt.Errorf("downloading the text: %w", err)
		}
		content.Kind, content.MimeType, content.Data, content.Truncated = MediaText, mimeType, data, over
		return content, nil

	case mimeType == "application/pdf":
		if document.Size > pdfMaxBytes {
			return MediaContent{}, fmt.Errorf("the PDF is %d MB, more than the %d MB a call takes",
				document.Size>>20, pdfMaxBytes>>20)
		}
		data, over, err := u.fetch(ctx, location, pdfMaxBytes)
		if err != nil {
			return MediaContent{}, fmt.Errorf("downloading the PDF: %w", err)
		}
		if over {
			return MediaContent{}, fmt.Errorf("the PDF is larger than %d MB", pdfMaxBytes>>20)
		}
		content.Kind, content.MimeType, content.Data = MediaPDF, mimeType, data
		content.Text, content.Pages, content.TextNote = pdfText(data)
		return content, nil

	default:
		return MediaContent{}, refusal(attachment)
	}
}

// pdfText pulls the text out of a PDF. A PDF this cannot read, or one that trips it up,
// costs the text, never the call.
func pdfText(data []byte) (text string, pages int, note string) {
	defer func() {
		if recover() != nil {
			text, pages, note = "", 0, "the text could not be pulled out of this PDF"
		}
	}()

	result, err := pdftext.Extract(data, textMaxBytes)
	if err != nil {
		return "", 0, "no text: " + err.Error()
	}
	return result.Text, result.Pages, result.Summary()
}

// photoSize is one size of a photo as Telegram offers it.
type photoSize struct {
	kind          string
	width, height int
}

// photoSizeFor picks the largest size whose long side fits, or the smallest there is when
// none does.
func photoSizeFor(sizes []tg.PhotoSizeClass, side int) (photoSize, bool) {
	var all []photoSize
	for _, raw := range sizes {
		switch size := raw.(type) {
		case *tg.PhotoSize:
			all = append(all, photoSize{size.Type, size.W, size.H})
		case *tg.PhotoSizeProgressive:
			all = append(all, photoSize{size.Type, size.W, size.H})
		}
	}
	if len(all) == 0 {
		return photoSize{}, false
	}

	best, smallest := -1, 0
	for i, size := range all {
		area := size.width * size.height
		if max(size.width, size.height) <= side && (best < 0 || area > all[best].width*all[best].height) {
			best = i
		}
		if area < all[smallest].width*all[smallest].height {
			smallest = i
		}
	}
	if best < 0 {
		best = smallest
	}
	return all[best], true
}

// scaled makes an image small enough to look at: at most imageMaxSide on its long side,
// as a JPEG. An image the standard library cannot read is passed on as it is when it is
// small enough, and refused otherwise.
func scaled(content MediaContent) (MediaContent, error) {
	source, _, err := image.Decode(bytes.NewReader(content.Data))
	if err != nil {
		if len(content.Data) <= imageRecodeBytes {
			return content, nil
		}
		return MediaContent{}, fmt.Errorf("the image is %d MB in a format this server cannot make smaller (%s)",
			len(content.Data)>>20, content.MimeType)
	}

	result := scaleDown(source, imageMaxSide)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, result, &jpeg.Options{Quality: imageQuality}); err != nil {
		return MediaContent{}, fmt.Errorf("making the image smaller: %w", err)
	}

	bounds := result.Bounds()
	content.Data, content.MimeType, content.Scaled = out.Bytes(), "image/jpeg", true
	content.Width, content.Height = bounds.Dx(), bounds.Dy()
	return content, nil
}

// scaleDown shrinks an image so its long side is at most side, averaging the source pixels
// under each target pixel: slower than taking one of them, and without the jagged text a
// screenshot shrunk that way gets.
func scaleDown(source image.Image, side int) *image.RGBA {
	bounds := source.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width == 0 || height == 0 {
		return image.NewRGBA(image.Rect(0, 0, 0, 0))
	}

	targetW, targetH := width, height
	if longest := max(width, height); longest > side {
		targetW = max(1, width*side/longest)
		targetH = max(1, height*side/longest)
	}

	target := image.NewRGBA(image.Rect(0, 0, targetW, targetH))
	for y := 0; y < targetH; y++ {
		y0 := bounds.Min.Y + y*height/targetH
		y1 := max(y0+1, bounds.Min.Y+(y+1)*height/targetH)
		for x := 0; x < targetW; x++ {
			x0 := bounds.Min.X + x*width/targetW
			x1 := max(x0+1, bounds.Min.X+(x+1)*width/targetW)

			var r, g, b, a, n uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					cr, cg, cb, ca := source.At(sx, sy).RGBA()
					r, g, b, a, n = r+uint64(cr), g+uint64(cg), b+uint64(cb), a+uint64(ca), n+1
				}
			}
			target.SetRGBA(x, y, color.RGBA{
				R: uint8(r / n >> 8), G: uint8(g / n >> 8), B: uint8(b / n >> 8), A: uint8(a / n >> 8),
			})
		}
	}
	return target
}
