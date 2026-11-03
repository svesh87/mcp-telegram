package telegram

import (
	"context"
	"fmt"
	"time"

	"github.com/gotd/td/telegram/query"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// TopicTitle names one topic of a forum, asked of Telegram once and remembered: a title
// is for showing, and asking again on every read would cost a request each time.
func (u *UserClient) TopicTitle(ctx context.Context, chatID int64, topicID int) (string, error) {
	key := topicKey{chatID, topicID}
	u.mu.Lock()
	title, ok := u.topicTitles[key]
	u.mu.Unlock()
	if ok {
		return title, nil
	}

	if err := u.Wait(ctx); err != nil {
		return "", err
	}
	peer, err := u.resolve(ctx, chatID)
	if err != nil {
		return "", err
	}

	answer, err := u.api().MessagesGetForumTopicsByID(ctx, &tg.MessagesGetForumTopicsByIDRequest{Peer: peer, Topics: []int{topicID}})
	if err != nil {
		return "", fmt.Errorf("reading topic %d of chat %d: %w", topicID, chatID, err)
	}
	for _, raw := range answer.Topics {
		if topic, ok := raw.(*tg.ForumTopic); ok && topic.ID == topicID {
			title = topic.Title
		}
	}

	u.mu.Lock()
	if u.topicTitles == nil {
		u.topicTitles = map[topicKey]string{}
	}
	u.topicTitles[key] = title
	u.mu.Unlock()
	return title, nil
}

type topicKey struct {
	chat  int64
	topic int
}

// MessagesByID reads messages of a chat by their identifiers, in one request: what the
// compact answers quote when a message answers one that came in an earlier batch.
// Messages that are gone are left out.
func (u *UserClient) MessagesByID(ctx context.Context, chatID int64, ids []int) ([]Message, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if err := u.Wait(ctx); err != nil {
		return nil, err
	}
	peer, err := u.resolve(ctx, chatID)
	if err != nil {
		return nil, err
	}

	raw, err := query.Messages(u.api()).GetMessages(ctx, peer, ids...)
	if err != nil {
		return nil, fmt.Errorf("reading messages of chat %d: %w", chatID, err)
	}

	var messages []Message
	for _, elem := range raw {
		if message, ok := ConvertMessage(elem, chatID, NewEntities(nil, nil)); ok {
			messages = append(messages, message)
		}
	}
	return messages, nil
}

// topicBatch is how many topics one request asks for; Telegram caps it at a hundred.
const topicBatch = 100

// Topic is one topic of a forum: a supergroup split into threads. Its identifier is the
// thread_id the history and search tools take.
type Topic struct {
	ID          int        `json:"id"`
	Title       string     `json:"title"`
	TopMessage  int        `json:"top_message"`
	Created     time.Time  `json:"created"`
	LastMessage *time.Time `json:"last_message,omitempty"`
	UnreadCount int        `json:"unread_count,omitempty"`
	Pinned      bool       `json:"pinned,omitempty"`
	Closed      bool       `json:"closed,omitempty"`
	Hidden      bool       `json:"hidden,omitempty"`
	Link        string     `json:"link,omitempty"`
}

// Topics lists the topics of a forum, every one of them, in the order Telegram keeps
// them: pinned first, then by the latest message.
func (u *UserClient) Topics(ctx context.Context, chatID int64) ([]Topic, error) {
	if err := u.Wait(ctx); err != nil {
		return nil, err
	}

	peer, err := u.resolve(ctx, chatID)
	if err != nil {
		return nil, err
	}
	if _, ok := peer.(*tg.InputPeerChannel); !ok {
		return nil, fmt.Errorf("chat %d is not a forum: only a supergroup can have topics", chatID)
	}

	chat, _ := u.cache.chat(chatID)
	request := &tg.MessagesGetForumTopicsRequest{Peer: peer, Limit: topicBatch}
	var topics []Topic
	seen := map[int]bool{}

	for {
		answer, err := u.api().MessagesGetForumTopics(ctx, request)
		if err != nil {
			if tgerr.Is(err, "CHANNEL_FORUM_MISSING") {
				return nil, fmt.Errorf("chat %d is not a forum: it has no topics, read it with the history tool", chatID)
			}
			return nil, fmt.Errorf("reading the topics of chat %d: %w", chatID, err)
		}

		dates := map[int]int{}
		for _, raw := range answer.Messages {
			switch message := raw.(type) {
			case *tg.Message:
				dates[message.ID] = message.Date
			case *tg.MessageService:
				dates[message.ID] = message.Date
			}
		}

		added := 0
		var last *tg.ForumTopic
		for _, raw := range answer.Topics {
			topic, ok := raw.(*tg.ForumTopic)
			if !ok || seen[topic.ID] {
				continue
			}
			seen[topic.ID] = true
			added++
			last = topic

			entry := Topic{
				ID:          topic.ID,
				Title:       topic.Title,
				TopMessage:  topic.TopMessage,
				Created:     time.Unix(int64(topic.Date), 0).UTC(),
				UnreadCount: topic.UnreadCount,
				Pinned:      topic.Pinned,
				Closed:      topic.Closed,
				Hidden:      topic.Hidden,
				Link:        MessageLink(chat, topic.ID, 0),
			}
			if date, ok := dates[topic.TopMessage]; ok {
				at := time.Unix(int64(date), 0).UTC()
				entry.LastMessage = &at
			}
			topics = append(topics, entry)

			u.mu.Lock()
			if u.topicTitles == nil {
				u.topicTitles = map[topicKey]string{}
			}
			u.topicTitles[topicKey{chatID, topic.ID}] = topic.Title
			u.mu.Unlock()
		}

		// The next page starts after the last topic of this one, which Telegram names by
		// the topic, its latest message and that message's date.
		if added == 0 || len(answer.Topics) < topicBatch || len(topics) >= answer.Count {
			return topics, nil
		}
		request.OffsetTopic = last.ID
		request.OffsetID = last.TopMessage
		request.OffsetDate = dates[last.TopMessage]
	}
}
