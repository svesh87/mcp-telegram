package telegram

import (
	"context"
	"fmt"
	"reflect"

	"github.com/gotd/td/telegram/query"
	"github.com/gotd/td/tg"
)

// Every reading tool hands a message over in this server's own shape, which keeps what
// callers have asked for and drops the rest. When that shape comes back empty or odd, the
// question is what Telegram actually sent, and Raw answers it: the message as gotd decoded
// it, field by field, with nothing interpreted.

// rawTypeKey names the constructor of a value in a raw message: "message",
// "messageMediaPhoto", "pageBlockParagraph". It sorts before the field names.
const rawTypeKey = "@type"

// Raw reads one message and answers it as gotd's own structure, ready to be encoded as
// JSON: every constructor under "@type", the fields under their gotd names. Fields at their
// zero value are left out, and binary fields (photo previews, file references) are
// replaced by their length, {"bytes": 29}, which is all a reader of a message needs of them.
func (u *UserClient) Raw(ctx context.Context, chatID int64, messageID int) (any, error) {
	if err := u.Wait(ctx); err != nil {
		return nil, err
	}

	peer, err := u.resolve(ctx, chatID)
	if err != nil {
		return nil, err
	}

	raw, err := query.Messages(u.api()).GetMessages(ctx, peer, messageID)
	if err != nil {
		return nil, fmt.Errorf("reading message %d of chat %d: %w", messageID, chatID, err)
	}
	for _, message := range raw {
		// Telegram answers a message that is gone, or never was, with an empty one.
		if _, empty := message.(*tg.MessageEmpty); empty || message.GetID() != messageID {
			continue
		}
		return rawValue(reflect.ValueOf(message)), nil
	}

	return nil, fmt.Errorf("message %d is not in chat %d: it was deleted, or there never was one", messageID, chatID)
}

// rawValue turns a decoded value into maps, lists and plain values.
func rawValue(value reflect.Value) any {
	switch value.Kind() {
	case reflect.Interface, reflect.Pointer:
		if value.IsNil() {
			return nil
		}
		return rawValue(value.Elem())

	case reflect.Struct:
		out := map[string]any{}
		if value.CanAddr() {
			if named, ok := value.Addr().Interface().(interface{ TypeName() string }); ok {
				out[rawTypeKey] = named.TypeName()
			}
		}
		for i := 0; i < value.NumField(); i++ {
			field := value.Type().Field(i)
			if !field.IsExported() || value.Field(i).IsZero() {
				continue
			}
			out[field.Name] = rawValue(value.Field(i))
		}
		return out

	case reflect.Slice, reflect.Array:
		if value.Type().Elem().Kind() == reflect.Uint8 {
			return map[string]any{"bytes": value.Len()}
		}
		list := make([]any, 0, value.Len())
		for i := 0; i < value.Len(); i++ {
			list = append(list, rawValue(value.Index(i)))
		}
		return list

	case reflect.Bool:
		return value.Bool()
	case reflect.String:
		return value.String()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return value.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return value.Uint()
	case reflect.Float32, reflect.Float64:
		return value.Float()

	default:
		// Nothing in Telegram's schema decodes into anything else; said rather than dropped.
		return "a value of type " + value.Type().String()
	}
}
