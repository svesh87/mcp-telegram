package transport

import (
	"net/http"
	"strings"
)

// The feeds agents keep on this server are shown on the accounts page, so the owner can
// see how far the scheduled readers got. Besides showing them the page can delete a feed,
// after asking, and merge slices of one chat that caught up back into one feed.

// progress fills the accounts page with the feeds.
func (web *Web) progress(v *view) {
	if web.Feeds != nil {
		v.Feeds = web.Feeds.List()
		v.ShowFeeds = true
	}
}

func (web *Web) confirmDeleteFeed(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if web.Feeds == nil {
		http.NotFound(w, r)
		return
	}
	if _, ok := web.Feeds.Get(name); !ok {
		http.Error(w, "there is no such feed", http.StatusNotFound)
		return
	}

	v := web.newView(r, "Удалить фид "+name)
	v.Name = name
	web.render(w, http.StatusOK, "delete-feed", v)
}

func (web *Web) deleteFeed(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if web.Feeds == nil {
		http.NotFound(w, r)
		return
	}

	v := web.newView(r, "Удалить фид "+name)
	v.Name = name
	if r.PostFormValue("confirm") != name {
		v.Error = "Чтобы удалить фид, введите его имя."
		web.render(w, http.StatusBadRequest, "delete-feed", v)
		return
	}
	if err := web.Feeds.Delete(name); err != nil {
		v.Error = err.Error()
		web.render(w, http.StatusNotFound, "delete-feed", v)
		return
	}

	web.event(r, "feed deleted", "feed", name)
	web.redirect(w, r, "/accounts?done=feed-deleted")
}

// mergeFeeds merges the feeds ticked on the accounts page into one, under the name typed
// or, without one, what their names have in common. The store refuses what a merge would
// lose messages by: slices that have not caught up, leased ones, ones of other chats.
func (web *Web) mergeFeeds(w http.ResponseWriter, r *http.Request) {
	if web.Feeds == nil {
		http.NotFound(w, r)
		return
	}

	names := r.PostForm["feed"]
	merged, err := web.Feeds.Merge(names, r.PostFormValue("name"))
	if err != nil {
		v := web.accountsView(r)
		v.Error = "Фиды не объединены: " + err.Error()
		web.render(w, http.StatusBadRequest, "accounts", v)
		return
	}

	web.event(r, "feeds merged", "feeds", strings.Join(names, ","), "into", merged.Name)
	web.redirect(w, r, "/accounts?done=feeds-merged")
}
