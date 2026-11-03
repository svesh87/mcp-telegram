package telegram

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// A topic, or the comments under a post, is read as the replies to its first message, with
// the pages and bounds of a whole history, and every message says which thread it is in.
func TestHistoryOfOneThread(t *testing.T) {
	january := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	inTopic := func(id int, text string) tg.MessageClass {
		message := &tg.Message{ID: id, Date: int(january.Unix()) + id, Message: text,
			PeerID: &tg.PeerChannel{ChannelID: 1111111111}, FromID: &tg.PeerUser{UserID: 42}}
		message.SetReplyTo(&tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 8})
		return message
	}
	answer := &tg.Message{ID: 12, Date: int(january.Unix()) + 12, Message: "an answer",
		PeerID: &tg.PeerChannel{ChannelID: 1111111111}, FromID: &tg.PeerUser{UserID: 42}}
	answer.SetReplyTo(&tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 10, ReplyToTopID: 8})

	invoker := &fakeInvoker{
		t:     t,
		users: []tg.UserClass{&tg.User{ID: 42, FirstName: "Anna"}},
		pages: [][]tg.MessageClass{{answer, inTopic(10, "a question")}},
	}

	messages, err := wired(t, invoker).History(context.Background(), ChannelChatID(1111111111),
		HistoryOptions{ThreadID: 8})
	if err != nil {
		t.Fatalf("History: %v", err)
	}

	if len(invoker.repliesTo) == 0 || invoker.repliesTo[0] != 8 {
		t.Errorf("the thread was read as replies to %v", invoker.repliesTo)
	}
	if len(messages) != 2 || messages[0].ID != 10 {
		t.Fatalf("the thread is %v", ids(messages))
	}
	for _, message := range messages {
		if message.ThreadID != 8 {
			t.Errorf("message %d is in thread %d", message.ID, message.ThreadID)
		}
	}
	// A message straight in a topic answers the topic, not a person; an answer answers.
	if messages[0].ReplyToMessageID != 0 || messages[1].ReplyToMessageID != 10 {
		t.Errorf("replies are %d and %d", messages[0].ReplyToMessageID, messages[1].ReplyToMessageID)
	}
	// The chat has no username, so the link goes through its number.
	if messages[0].Link != "https://t.me/c/1111111111/10?thread=8" {
		t.Errorf("the link is %q", messages[0].Link)
	}
}

// The first message of a comment thread is not a reply to anything and is in the thread
// all the same.
func TestTheFirstMessageOfAThread(t *testing.T) {
	invoker := &fakeInvoker{t: t, pages: [][]tg.MessageClass{{chatMessage(55, time.Now(), "the post")}}}

	messages, err := wired(t, invoker).History(context.Background(), ChannelChatID(1111111111),
		HistoryOptions{ThreadID: 55})
	if err != nil || len(messages) != 1 {
		t.Fatalf("History = (%v, %v)", messages, err)
	}
	if messages[0].ThreadID != 55 {
		t.Errorf("the post is in thread %d", messages[0].ThreadID)
	}
}

func TestTheMessageThatOpensATopicIsTheTopic(t *testing.T) {
	message, ok := ConvertMessage(&tg.MessageService{ID: 8, Date: 1, Action: &tg.MessageActionTopicCreate{Title: "visas"}},
		-100, NewEntities(nil, nil))
	if !ok || message.ThreadID != 8 {
		t.Errorf("the topic's first message is %+v", message)
	}
}

func TestMessageLinks(t *testing.T) {
	cases := []struct {
		chat    Chat
		message int
		thread  int
		want    string
	}{
		{Chat{ID: -1001234567891, Kind: ChatKindGroup, Username: "example_forum"}, 352310, 352309,
			"https://t.me/example_forum/352310?thread=352309"},
		{Chat{ID: -1001234567891, Kind: ChatKindGroup, Username: "example_forum"}, 8, 8, "https://t.me/example_forum/8"},
		{Chat{ID: -1001234567890, Kind: ChatKindGroup}, 33422, 0, "https://t.me/c/1234567890/33422"},
		{Chat{ID: -100, Kind: ChatKindGroup}, 5, 0, ""},
		{Chat{ID: 42, Kind: ChatKindUser, Username: "anna"}, 5, 0, ""},
	}
	for _, c := range cases {
		if got := MessageLink(c.chat, c.message, c.thread); got != c.want {
			t.Errorf("MessageLink(%+v, %d, %d) = %q, want %q", c.chat, c.message, c.thread, got, c.want)
		}
	}
}

// Every topic, across pages, with the date of its latest message, and a clear refusal for
// a chat that is not a forum.
func TestTopics(t *testing.T) {
	page := func(from, to int) []tg.ForumTopicClass {
		var topics []tg.ForumTopicClass
		for id := from; id <= to; id++ {
			topics = append(topics, &tg.ForumTopic{ID: id, Title: "topic", TopMessage: id * 10, Date: 1})
		}
		return topics
	}

	invoker := &fakeInvoker{
		t:             t,
		topics:        [][]tg.ForumTopicClass{page(1, topicBatch), page(topicBatch+1, topicBatch+3)},
		topicCount:    topicBatch + 3,
		topicMessages: []tg.MessageClass{&tg.Message{ID: 10, Date: 1700000000}},
	}
	client := wired(t, invoker)

	topics, err := client.Topics(context.Background(), ChannelChatID(1111111111))
	if err != nil {
		t.Fatalf("Topics: %v", err)
	}
	if len(topics) != topicBatch+3 {
		t.Fatalf("got %d topics", len(topics))
	}
	if len(invoker.topicOffsets) != 2 || invoker.topicOffsets[1] != topicBatch {
		t.Errorf("the pages started at topics %v", invoker.topicOffsets)
	}
	if topics[0].LastMessage == nil || topics[0].LastMessage.Unix() != 1700000000 {
		t.Errorf("the first topic is %+v", topics[0])
	}
	if topics[0].Link != "https://t.me/c/1111111111/1" {
		t.Errorf("the first topic's link is %q", topics[0].Link)
	}

	invoker.topicsErr = tgerr.New(400, "CHANNEL_FORUM_MISSING")
	if _, err := client.Topics(context.Background(), ChannelChatID(1111111111)); err == nil ||
		!strings.Contains(err.Error(), "not a forum") {
		t.Errorf("a chat that is not a forum: %v", err)
	}
	invoker.topicsErr = errDown
	if _, err := client.Topics(context.Background(), ChannelChatID(1111111111)); err == nil {
		t.Error("a failed read was taken for no topics")
	}

	// A person or a basic group has no topics at all.
	client.cache.addUsers([]tg.UserClass{&tg.User{ID: 42, AccessHash: 1}})
	if _, err := client.Topics(context.Background(), UserChatID(42)); err == nil || !strings.Contains(err.Error(), "not a forum") {
		t.Errorf("topics of a person: %v", err)
	}
}

// A topic's title is asked once and remembered; the topic list fills the memory as well.
func TestTopicTitle(t *testing.T) {
	invoker := &fakeInvoker{t: t, topics: [][]tg.ForumTopicClass{{&tg.ForumTopic{ID: 8, Title: "ВНЖ"}}}}
	client := wired(t, invoker)

	for i := 0; i < 2; i++ {
		title, err := client.TopicTitle(context.Background(), ChannelChatID(1111111111), 8)
		if err != nil || title != "ВНЖ" {
			t.Fatalf("TopicTitle = (%q, %v)", title, err)
		}
	}
	if strings.Count(strings.Join(invoker.calls, ","), "getForumTopicsByID") != 1 {
		t.Errorf("Telegram was asked %v", invoker.calls)
	}

	// A topic that is not there has no title, and that is remembered too.
	if title, err := client.TopicTitle(context.Background(), ChannelChatID(1111111111), 9); err != nil || title != "" {
		t.Errorf("a missing topic: (%q, %v)", title, err)
	}

	invoker.topics = [][]tg.ForumTopicClass{{&tg.ForumTopic{ID: 20, Title: "Банки"}}}
	invoker.topicCount = 1
	if _, err := client.Topics(context.Background(), ChannelChatID(1111111111)); err != nil {
		t.Fatal(err)
	}
	calls := len(invoker.calls)
	if title, _ := client.TopicTitle(context.Background(), ChannelChatID(1111111111), 20); title != "Банки" || len(invoker.calls) != calls {
		t.Errorf("a title from the topic list: %q after %v", title, invoker.calls)
	}

	invoker.topicsErr = errDown
	if _, err := client.TopicTitle(context.Background(), ChannelChatID(1111111111), 30); !errors.Is(err, errDown) {
		t.Errorf("a failed lookup: %v", err)
	}
	if _, err := broken(testClient()).TopicTitle(context.Background(), 1, 1); !errors.Is(err, errDown) {
		t.Errorf("a broken account: %v", err)
	}
	if _, err := ready(testClient()).TopicTitle(context.Background(), ChannelChatID(5), 1); err == nil {
		t.Error("an unknown chat was asked")
	}
}

func TestMessagesByID(t *testing.T) {
	invoker := &fakeInvoker{t: t, byID: []tg.MessageClass{
		&tg.Message{ID: 40, Date: 1, Message: "the question", PeerID: &tg.PeerChannel{ChannelID: 1111111111}},
		&tg.MessageEmpty{ID: 41},
	}}
	client := wired(t, invoker)

	messages, err := client.MessagesByID(context.Background(), ChannelChatID(1111111111), []int{40, 41})
	if err != nil || len(messages) != 1 || messages[0].Text != "the question" {
		t.Errorf("MessagesByID = (%+v, %v)", messages, err)
	}
	if messages, err := client.MessagesByID(context.Background(), ChannelChatID(1111111111), nil); err != nil || messages != nil {
		t.Error("nothing asked was answered")
	}

	invoker.fail = errDown
	if _, err := client.MessagesByID(context.Background(), ChannelChatID(1111111111), []int{1}); !errors.Is(err, errDown) {
		t.Errorf("a failed read: %v", err)
	}
	if _, err := broken(testClient()).MessagesByID(context.Background(), 1, []int{1}); !errors.Is(err, errDown) {
		t.Errorf("a broken account: %v", err)
	}
	if _, err := ready(testClient()).MessagesByID(context.Background(), ChannelChatID(5), []int{1}); err == nil {
		t.Error("an unknown chat was read")
	}
}

// A chat the account knows is not looked up by its username again.
func TestUsernamesAreFoundInTheCacheFirst(t *testing.T) {
	invoker := &fakeInvoker{t: t}
	client := wired(t, invoker)
	client.cache.addChats([]tg.ChatClass{&tg.Channel{ID: 1234567891, AccessHash: 3, Title: "Гайд", Username: "example_forum", Megagroup: true}})

	chat, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefUsername, Username: "EXAMPLE_forum"})
	if err != nil || chat.ID != -1001234567891 {
		t.Errorf("ResolveChat = (%+v, %v)", chat, err)
	}
	if len(invoker.calls) != 0 {
		t.Errorf("Telegram was asked %v", invoker.calls)
	}
}

func TestLinksToMessagesAndTopics(t *testing.T) {
	cases := []struct {
		raw  string
		want ChatRef
	}{
		{"https://t.me/example_forum/352309", ChatRef{Kind: RefUsername, Username: "example_forum", Message: 352309}},
		{"https://t.me/example_forum/8/352310", ChatRef{Kind: RefUsername, Username: "example_forum", Thread: 8, Message: 352310}},
		{"https://t.me/example_chat/33422?thread=33400", ChatRef{Kind: RefUsername, Username: "example_chat", Thread: 33400, Message: 33422}},
		{"t.me/c/1234567890/7/33422", ChatRef{Kind: RefID, ID: -1001234567890, Thread: 7, Message: 33422}},
		{"t.me/c/1234567890/33422#x", ChatRef{Kind: RefID, ID: -1001234567890, Message: 33422}},
		{"t.me/s/example_forum/9", ChatRef{Kind: RefUsername, Username: "example_forum", Message: 9}},
	}
	for _, c := range cases {
		got, err := ParseChatRef(c.raw)
		if err != nil || got != c.want {
			t.Errorf("%q = (%+v, %v), want %+v", c.raw, got, err, c.want)
		}
	}

	for _, raw := range []string{"t.me/example_forum/abc", "t.me/example_forum/1/2/3", "t.me/example_forum/0"} {
		if got, err := ParseChatRef(raw); err == nil {
			t.Errorf("%q was taken for %+v", raw, got)
		}
	}
}
