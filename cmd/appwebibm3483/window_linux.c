// Copyright 2026 by moshix. All rights reserved.

// Linux window: a GTK 3 window holding a WebKitGTK 4.1 web view (the
// system web engine, not a browser) that shows the terminal page served
// on loopback. Closing the window ends gtk_main, so ib_run_window returns
// to Go, which then shuts the server down cleanly.
//
// IND$FILE file transfer: <input type=file> (Send) gets WebKitGTK's own
// file chooser; a blob: link with a download attribute (Receive) becomes
// a download saved where the user picks in a save dialog.

#include <gtk/gtk.h>
#include <webkit2/webkit2.h>
#include <string.h>
#include "window.h"

static GtkWidget *window;   // the one window, NULL when closed
static char *page_origin;   // "http://127.0.0.1:53483", without slash

// own_page: only the terminal's own server is shown in the window.
static gboolean own_page(const char *uri) {
	size_t n = strlen(page_origin);
	return strncmp(uri, page_origin, n) == 0 && (uri[n] == '/' || uri[n] == 0);
}

// on_decide_policy sends links to anything but our server to the default
// browser instead of replacing the terminal in this window.
static gboolean on_decide_policy(WebKitWebView *wv, WebKitPolicyDecision *d,
	WebKitPolicyDecisionType type, gpointer data) {
	if (type != WEBKIT_POLICY_DECISION_TYPE_NAVIGATION_ACTION &&
		type != WEBKIT_POLICY_DECISION_TYPE_NEW_WINDOW_ACTION) {
		return FALSE; // responses: default handling
	}
	WebKitNavigationAction *a = webkit_navigation_policy_decision_get_navigation_action(
		WEBKIT_NAVIGATION_POLICY_DECISION(d));
	const char *uri = webkit_uri_request_get_uri(webkit_navigation_action_get_request(a));
	// the page's own downloads (file transfer Receive) are blob: links;
	// they are saved, never shown in place of the terminal
	if (type == WEBKIT_POLICY_DECISION_TYPE_NAVIGATION_ACTION &&
		g_str_has_prefix(uri, "blob:")) {
		webkit_policy_decision_download(d);
		return TRUE;
	}
	if (type == WEBKIT_POLICY_DECISION_TYPE_NAVIGATION_ACTION &&
		(own_page(uri) || strncmp(uri, "about:", 6) == 0)) {
		webkit_policy_decision_use(d);
		return TRUE;
	}
	if (g_str_has_prefix(uri, "http://") || g_str_has_prefix(uri, "https://")) {
		g_app_info_launch_default_for_uri(uri, NULL, NULL);
	}
	webkit_policy_decision_ignore(d);
	return TRUE;
}

// on_decide_destination asks where a download goes: a save dialog in the
// Downloads folder, prefilled with the name the page chose. Cancel
// cancels the download.
static gboolean on_decide_destination(WebKitDownload *dl, const char *name, gpointer data) {
	GtkWidget *d = gtk_file_chooser_dialog_new("Save the received file",
		GTK_WINDOW(window), GTK_FILE_CHOOSER_ACTION_SAVE,
		"_Cancel", GTK_RESPONSE_CANCEL, "_Save", GTK_RESPONSE_ACCEPT, NULL);
	GtkFileChooser *fc = GTK_FILE_CHOOSER(d);
	gtk_file_chooser_set_do_overwrite_confirmation(fc, TRUE);
	const char *dir = g_get_user_special_dir(G_USER_DIRECTORY_DOWNLOAD);
	if (dir != NULL) {
		gtk_file_chooser_set_current_folder(fc, dir);
	}
	gtk_file_chooser_set_current_name(fc, name != NULL && *name ? name : "download.bin");
	if (gtk_dialog_run(GTK_DIALOG(d)) == GTK_RESPONSE_ACCEPT) {
		char *uri = gtk_file_chooser_get_uri(fc);
		webkit_download_set_allow_overwrite(dl, TRUE); // confirmed above
		webkit_download_set_destination(dl, uri);
		g_free(uri);
	} else {
		webkit_download_cancel(dl);
	}
	gtk_widget_destroy(d);
	return TRUE;
}

static void on_download_started(WebKitWebContext *ctx, WebKitDownload *dl, gpointer data) {
	g_signal_connect(dl, "decide-destination", G_CALLBACK(on_decide_destination), NULL);
}

// The web process can crash or be killed; reloading reconnects the page
// to the still running server.
static void on_crashed(WebKitWebView *wv, gpointer data) {
	webkit_web_view_reload(wv);
}

static void on_destroy(GtkWidget *w, gpointer data) {
	window = NULL;
	gtk_main_quit();
}

// new_context returns a web context whose cookies and localStorage (the
// page's settings) are kept on disk under ~/.local/share/appwebibm3483.
// The default context would keep cookies in memory only.
static WebKitWebContext *new_context(void) {
	char *data = g_build_filename(g_get_user_data_dir(), "appwebibm3483", NULL);
	char *cache = g_build_filename(g_get_user_cache_dir(), "appwebibm3483", NULL);
	WebKitWebsiteDataManager *mgr = webkit_website_data_manager_new(
		"base-data-directory", data, "base-cache-directory", cache, NULL);
	char *cookies = g_build_filename(data, "cookies.sqlite", NULL);
	webkit_cookie_manager_set_persistent_storage(
		webkit_website_data_manager_get_cookie_manager(mgr), cookies,
		WEBKIT_COOKIE_PERSISTENT_STORAGE_SQLITE);
	WebKitWebContext *ctx = webkit_web_context_new_with_website_data_manager(mgr);
	g_object_unref(mgr);
	g_free(cookies);
	g_free(cache);
	g_free(data);
	return ctx;
}

int ib_run_window(const char *url, const char *title, int w, int h) {
	if (!gtk_init_check(NULL, NULL)) {
		return -1; // no display
	}
	// origin = scheme://host:port, the part of url before its path
	const char *p = strstr(url, "://");
	const char *slash = p ? strchr(p + 3, '/') : NULL;
	page_origin = slash ? g_strndup(url, slash - url) : g_strdup(url);
	g_set_prgname("appwebibm3483");
	g_set_application_name(title);

	window = gtk_window_new(GTK_WINDOW_TOPLEVEL);
	gtk_window_set_title(GTK_WINDOW(window), title);
	gtk_window_set_default_size(GTK_WINDOW(window), w, h);
	g_signal_connect(window, "destroy", G_CALLBACK(on_destroy), NULL);

	WebKitWebContext *ctx = new_context();
	g_signal_connect(ctx, "download-started", G_CALLBACK(on_download_started), NULL);
	GtkWidget *wv = webkit_web_view_new_with_context(ctx);
	g_object_unref(ctx);
	WebKitSettings *s = webkit_web_view_get_settings(WEBKIT_WEB_VIEW(wv));
	// key clicks and the bell may sound without a click first
	webkit_settings_set_media_playback_requires_user_gesture(s, FALSE);
	g_signal_connect(wv, "decide-policy", G_CALLBACK(on_decide_policy), NULL);
	g_signal_connect(wv, "web-process-terminated", G_CALLBACK(on_crashed), NULL);
	gtk_container_add(GTK_CONTAINER(window), wv);
	webkit_web_view_load_uri(WEBKIT_WEB_VIEW(wv), url);

	gtk_widget_show_all(window);
	gtk_widget_grab_focus(wv);
	gtk_main(); // until the window is destroyed
	g_free(page_origin);
	page_origin = NULL;
	return 0;
}

// close_on_main runs on the GTK main loop (scheduled by ib_close_window).
static gboolean close_on_main(gpointer data) {
	if (window != NULL) {
		gtk_widget_destroy(window); // -> on_destroy -> gtk_main_quit
	}
	return G_SOURCE_REMOVE;
}

void ib_close_window(void) {
	// g_idle_add is safe from any thread; GTK itself is not
	g_idle_add(close_on_main, NULL);
}

void ib_alert(const char *app, const char *title, const char *msg) {
	if (!gtk_init_check(NULL, NULL)) {
		return;
	}
	g_set_application_name(app);
	GtkWidget *d = gtk_message_dialog_new(NULL, 0, GTK_MESSAGE_ERROR,
		GTK_BUTTONS_CLOSE, "%s", title);
	gtk_message_dialog_format_secondary_text(GTK_MESSAGE_DIALOG(d), "%s", msg);
	gtk_dialog_run(GTK_DIALOG(d));
	gtk_widget_destroy(d);
}
