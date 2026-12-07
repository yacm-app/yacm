// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

#ifndef YACM_WEBVIEW_H
#define YACM_WEBVIEW_H

void yacm_web_open(const char *id, const char *url, const char *datadir, const char *proxy);
void yacm_web_place(const char *id, int x, int y, int w, int h, int visible);
void yacm_web_navigate(const char *id, const char *action, const char *uri);
void yacm_web_eval(const char *id, const char *script);
void yacm_web_allow(const char *id, const char *host, const char *pem, const char *uri);
void yacm_web_close(const char *id);

#endif
