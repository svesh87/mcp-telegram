package transport

import (
	"net/http"
)

// The feeds and notes agents keep on this server are shown on the accounts page, so the
// owner can see how far the scheduled readers got. The page only shows them; besides that
// it can delete a feed or clear a collection, after asking.

// progress fills the accounts page with the feeds and collections.
func (web *Web) progress(v *view) {
	if web.Feeds != nil {
		v.Feeds = web.Feeds.List()
		v.ShowFeeds = true
	}
	if web.Notes != nil {
		v.ShowNotes = true
		collections, err := web.Notes.Collections()
		if err != nil {
			v.Warning = err.Error()
		}
		v.Collections = collections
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

func (web *Web) confirmClearNotes(w http.ResponseWriter, r *http.Request) {
	if web.Notes == nil {
		http.NotFound(w, r)
		return
	}
	v := web.newView(r, "Очистить коллекцию "+r.PathValue("name"))
	v.Name = r.PathValue("name")
	web.render(w, http.StatusOK, "clear-notes", v)
}

func (web *Web) clearNotes(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if web.Notes == nil {
		http.NotFound(w, r)
		return
	}

	v := web.newView(r, "Очистить коллекцию "+name)
	v.Name = name
	if r.PostFormValue("confirm") != name {
		v.Error = "Чтобы очистить коллекцию, введите её имя."
		web.render(w, http.StatusBadRequest, "clear-notes", v)
		return
	}
	if err := web.Notes.Clear(name); err != nil {
		v.Error = err.Error()
		web.render(w, http.StatusNotFound, "clear-notes", v)
		return
	}

	web.event(r, "notes cleared", "collection", name)
	web.redirect(w, r, "/accounts?done=notes-cleared")
}
