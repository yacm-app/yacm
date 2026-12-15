// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

//go:build linux && desktop && webkit2_41 && cgo

// Browser views over YACM's window. Every call from Go is queued to the GTK
// main loop (g_idle_add); events go back through the exported Go functions.

#include <stdlib.h>
#include <string.h>
#include <gtk/gtk.h>
#include <webkit2/webkit2.h>
#include "webview_native.h"
#include "_cgo_export.h"

typedef struct {
	char *id;
	WebKitWebView *view;
	WebKitWebContext *ctx;
	int x, y, w, h, visible;
} yacm_view;

static GHashTable *views; // id -> yacm_view*
static GtkWidget *overlay;  // put around Wails' own view on first use

// ---- finding YACM's window ----

static WebKitWebView *find_webview(GtkWidget *w) {
	if (WEBKIT_IS_WEB_VIEW(w)) return WEBKIT_WEB_VIEW(w);
	if (!GTK_IS_CONTAINER(w)) return NULL;
	GList *kids = gtk_container_get_children(GTK_CONTAINER(w));
	WebKitWebView *found = NULL;
	for (GList *l = kids; l && !found; l = l->next) found = find_webview(GTK_WIDGET(l->data));
	g_list_free(kids);
	return found;
}

// place_child puts a page exactly where the tab's body is (halign and
// margins alone let it grow to the overlay's edge).
static gboolean place_child(GtkOverlay *ov, GtkWidget *child, GdkRectangle *alloc, gpointer data) {
	yacm_view *v = g_object_get_data(G_OBJECT(child), "yacm-view");
	if (!v) return FALSE;
	alloc->x = v->x;
	alloc->y = v->y;
	alloc->width = v->w > 1 ? v->w : 1;
	alloc->height = v->h > 1 ? v->h : 1;
	return TRUE;
}

// ensure_overlay wraps Wails' view in a GtkOverlay, once.
static GtkOverlay *ensure_overlay(void) {
	if (overlay) return GTK_OVERLAY(overlay);
	GList *tops = gtk_window_list_toplevels();
	WebKitWebView *main = NULL;
	for (GList *l = tops; l && !main; l = l->next) {
		if (GTK_IS_WINDOW(l->data) && gtk_widget_get_visible(GTK_WIDGET(l->data))) main = find_webview(GTK_WIDGET(l->data));
	}
	g_list_free(tops);
	if (!main) return NULL;
	GtkWidget *parent = gtk_widget_get_parent(GTK_WIDGET(main));
	if (!GTK_IS_BOX(parent)) return NULL;
	gboolean expand, fill;
	guint padding;
	GtkPackType pack;
	gtk_box_query_child_packing(GTK_BOX(parent), GTK_WIDGET(main), &expand, &fill, &padding, &pack);
	g_object_ref(main);
	gtk_container_remove(GTK_CONTAINER(parent), GTK_WIDGET(main));
	overlay = gtk_overlay_new();
	g_signal_connect(overlay, "get-child-position", G_CALLBACK(place_child), NULL);
	gtk_container_add(GTK_CONTAINER(overlay), GTK_WIDGET(main));
	g_object_unref(main);
	gtk_box_pack_start(GTK_BOX(parent), overlay, expand, fill, padding);
	gtk_widget_show(overlay);
	gtk_widget_show(GTK_WIDGET(main));
	gtk_widget_grab_focus(GTK_WIDGET(main));
	return GTK_OVERLAY(overlay);
}

// ---- events to Go ----

static void send_state(yacm_view *v) {
	const char *uri = webkit_web_view_get_uri(v->view);
	const char *title = webkit_web_view_get_title(v->view);
	goWebState(v->id, (char *)(uri ? uri : ""), (char *)(title ? title : ""),
		webkit_web_view_is_loading(v->view), webkit_web_view_can_go_back(v->view), webkit_web_view_can_go_forward(v->view));
}

static void on_notify(GObject *o, GParamSpec *p, gpointer data) { send_state((yacm_view *)data); }
static void on_load(WebKitWebView *wv, WebKitLoadEvent e, gpointer data) { send_state((yacm_view *)data); }

static gboolean on_tls(WebKitWebView *wv, char *uri, GTlsCertificate *cert, GTlsCertificateFlags errors, gpointer data) {
	yacm_view *v = data;
	gchar *pem = NULL;
	g_object_get(cert, "certificate-pem", &pem, NULL);
	GUri *u = g_uri_parse(uri, G_URI_FLAGS_NONE, NULL);
	const char *host = u ? g_uri_get_host(u) : "";
	goWebTLS(v->id, uri, (char *)(host ? host : ""), pem ? pem : "");
	if (u) g_uri_unref(u);
	g_free(pem);
	return TRUE; // no error page: YACM asks
}

static gboolean on_failed(WebKitWebView *wv, WebKitLoadEvent e, char *uri, GError *err, gpointer data) {
	yacm_view *v = data;
	if (g_error_matches(err, WEBKIT_NETWORK_ERROR, WEBKIT_NETWORK_ERROR_CANCELLED)) return FALSE;
	goWebError(v->id, uri, err ? err->message : "");
	return FALSE; // WebKit shows its error page too
}

static void on_crash(WebKitWebView *wv, WebKitWebProcessTerminationReason r, gpointer data) {
	goWebGone(((yacm_view *)data)->id);
}

static gboolean on_auth(WebKitWebView *wv, WebKitAuthenticationRequest *req, gpointer data) {
	yacm_view *v = data;
	char *user = NULL, *pass = NULL;
	const char *host = webkit_authentication_request_get_host(req);
	if (!goWebAuth(v->id, (char *)(host ? host : ""), webkit_authentication_request_is_for_proxy(req), webkit_authentication_request_is_retry(req), &user, &pass)) {
		return FALSE; // WebKit asks itself
	}
	WebKitCredential *c = webkit_credential_new(user, pass, WEBKIT_CREDENTIAL_PERSISTENCE_FOR_SESSION);
	webkit_authentication_request_authenticate(req, c);
	webkit_credential_free(c);
	memset(pass, 0, strlen(pass));
	free(user);
	free(pass);
	return TRUE;
}

// A link that opens a new window opens in the same view.
static GtkWidget *on_create(WebKitWebView *wv, WebKitNavigationAction *a, gpointer data) {
	WebKitURIRequest *r = webkit_navigation_action_get_request(a);
	if (r) webkit_web_view_load_uri(wv, webkit_uri_request_get_uri(r));
	return NULL;
}

// ---- calls from Go, run on the GTK thread ----

typedef struct {
	int op;
	char *id, *a, *b, *c, *d;
	int x, y, w, h, visible;
} req;

enum { OP_OPEN, OP_PLACE, OP_NAV, OP_EVAL, OP_ALLOW, OP_CLOSE };

static void free_req(req *r) {
	g_free(r->id); g_free(r->a); g_free(r->b); g_free(r->c); g_free(r->d);
	g_free(r);
}

static void apply_place(yacm_view *v) {
	if (!v->visible || v->w < 1 || v->h < 1) {
		gtk_widget_hide(GTK_WIDGET(v->view));
		return;
	}
	gtk_widget_show(GTK_WIDGET(v->view));
	gtk_widget_queue_resize(overlay);
}

static void destroy_view(gpointer p) {
	yacm_view *v = p;
	if (v->view) gtk_widget_destroy(GTK_WIDGET(v->view));
	if (v->ctx) g_object_unref(v->ctx);
	g_free(v->id);
	g_free(v);
}

static void do_open(req *r) {
	GtkOverlay *ov = ensure_overlay();
	if (!ov) {
		goWebError(r->id, r->a, "YACM's window was not found");
		return;
	}
	if (!views) views = g_hash_table_new_full(g_str_hash, g_str_equal, NULL, destroy_view);
	gchar *data = g_build_filename(r->b, "data", NULL);
	gchar *cache = g_build_filename(r->b, "cache", NULL);
	WebKitWebsiteDataManager *m = webkit_website_data_manager_new("base-data-directory", data, "base-cache-directory", cache, NULL);
	g_free(data);
	g_free(cache);
	webkit_website_data_manager_set_tls_errors_policy(m, WEBKIT_TLS_ERRORS_POLICY_FAIL);
	if (r->c && *r->c) {
		WebKitNetworkProxySettings *ps = webkit_network_proxy_settings_new(r->c, NULL);
		webkit_website_data_manager_set_network_proxy_settings(m, WEBKIT_NETWORK_PROXY_MODE_CUSTOM, ps);
		webkit_network_proxy_settings_free(ps);
	}
	gchar *cookies = g_build_filename(r->b, "cookies.sqlite", NULL);
	webkit_cookie_manager_set_persistent_storage(webkit_website_data_manager_get_cookie_manager(m), cookies, WEBKIT_COOKIE_PERSISTENT_STORAGE_SQLITE);
	g_free(cookies);

	yacm_view *v = g_new0(yacm_view, 1);
	v->id = g_strdup(r->id);
	v->ctx = webkit_web_context_new_with_website_data_manager(m);
	g_object_unref(m);
	v->view = WEBKIT_WEB_VIEW(webkit_web_view_new_with_context(v->ctx));
	WebKitSettings *s = webkit_web_view_get_settings(v->view);
	webkit_settings_set_enable_developer_extras(s, FALSE);
	webkit_settings_set_javascript_can_open_windows_automatically(s, FALSE);
	g_object_set_data(G_OBJECT(v->view), "yacm-view", v);
	gtk_overlay_add_overlay(ov, GTK_WIDGET(v->view));
	g_signal_connect(v->view, "notify::uri", G_CALLBACK(on_notify), v);
	g_signal_connect(v->view, "notify::title", G_CALLBACK(on_notify), v);
	g_signal_connect(v->view, "load-changed", G_CALLBACK(on_load), v);
	g_signal_connect(v->view, "load-failed", G_CALLBACK(on_failed), v);
	g_signal_connect(v->view, "load-failed-with-tls-errors", G_CALLBACK(on_tls), v);
	g_signal_connect(v->view, "web-process-terminated", G_CALLBACK(on_crash), v);
	g_signal_connect(v->view, "authenticate", G_CALLBACK(on_auth), v);
	g_signal_connect(v->view, "create", G_CALLBACK(on_create), v);
	g_hash_table_replace(views, v->id, v);
	gtk_widget_hide(GTK_WIDGET(v->view));
	webkit_web_view_load_uri(v->view, r->a);
}

static gboolean run_req(gpointer p) {
	req *r = p;
	yacm_view *v = (r->op != OP_OPEN && views) ? g_hash_table_lookup(views, r->id) : NULL;
	switch (r->op) {
	case OP_OPEN:
		do_open(r);
		break;
	case OP_PLACE:
		if (v) {
			v->x = r->x; v->y = r->y; v->w = r->w; v->h = r->h; v->visible = r->visible;
			apply_place(v);
		}
		break;
	case OP_NAV:
		if (!v) break;
		if (!strcmp(r->a, "back")) webkit_web_view_go_back(v->view);
		else if (!strcmp(r->a, "forward")) webkit_web_view_go_forward(v->view);
		else if (!strcmp(r->a, "reload")) webkit_web_view_reload(v->view);
		else if (!strcmp(r->a, "stop")) webkit_web_view_stop_loading(v->view);
		else if (!strcmp(r->a, "load") && r->b) webkit_web_view_load_uri(v->view, r->b);
		else if (!strcmp(r->a, "focus")) gtk_widget_grab_focus(GTK_WIDGET(v->view));
		break;
	case OP_EVAL:
		if (v) webkit_web_view_evaluate_javascript(v->view, r->a, -1, NULL, NULL, NULL, NULL, NULL);
		break;
	case OP_ALLOW:
		if (v) {
			GError *err = NULL;
			GTlsCertificate *c = g_tls_certificate_new_from_pem(r->b, -1, &err);
			if (c) {
				webkit_web_context_allow_tls_certificate_for_host(v->ctx, c, r->a);
				g_object_unref(c);
				webkit_web_view_load_uri(v->view, r->c);
			} else {
				goWebError(v->id, r->c, err ? err->message : "bad certificate");
				g_clear_error(&err);
			}
		}
		break;
	case OP_CLOSE:
		if (v) g_hash_table_remove(views, r->id);
		break;
	}
	free_req(r);
	return G_SOURCE_REMOVE;
}

static void queue(int op, const char *id, const char *a, const char *b, const char *c) {
	req *r = g_new0(req, 1);
	r->op = op;
	r->id = g_strdup(id);
	r->a = g_strdup(a);
	r->b = g_strdup(b);
	r->c = g_strdup(c);
	g_idle_add(run_req, r);
}

void yacm_web_open(const char *id, const char *url, const char *datadir, const char *proxy) { queue(OP_OPEN, id, url, datadir, proxy); }
void yacm_web_navigate(const char *id, const char *action, const char *uri) { queue(OP_NAV, id, action, uri, NULL); }
void yacm_web_eval(const char *id, const char *script) { queue(OP_EVAL, id, script, NULL, NULL); }
void yacm_web_allow(const char *id, const char *host, const char *pem, const char *uri) { queue(OP_ALLOW, id, host, pem, uri); }
void yacm_web_close(const char *id) { queue(OP_CLOSE, id, NULL, NULL, NULL); }

void yacm_web_place(const char *id, int x, int y, int w, int h, int visible) {
	req *r = g_new0(req, 1);
	r->op = OP_PLACE;
	r->id = g_strdup(id);
	r->x = x; r->y = y; r->w = w; r->h = h; r->visible = visible;
	g_idle_add(run_req, r);
}
