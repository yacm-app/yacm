// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

//go:build darwin && desktop && cgo

// Browser views over YACM's window on macOS: a WKWebView laid over Wails'
// own view, in the same content view. Every call from Go runs on the main
// queue; events go back through the exported Go functions (webview_cgo.go).
//
// Cookies and storage: macOS 14 and newer keep them per session (a data
// store per session folder); macOS 13 keeps them only while the tab is open.
// A proxy (jump hosts) needs macOS 14.

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#import <Network/Network.h>
#import <Security/Security.h>
#import <CommonCrypto/CommonDigest.h>
#include <stdlib.h>
#include <string.h>
#include "webview_native.h"
#include "_cgo_export.h"

static NSString *const kOurs = @"yacm-web";

@interface YACMWeb : NSObject <WKNavigationDelegate, WKUIDelegate>
@property(nonatomic, copy) NSString *ident;
@property(nonatomic, strong) WKWebView *web;
@property(nonatomic, strong) NSMutableDictionary<NSString *, NSData *> *allowed;
@property(nonatomic) BOOL tlsAsked;
@property(nonatomic) NSRect place; // from the top left of Wails' view, in points
@property(nonatomic) BOOL visible;
@end

static NSMutableDictionary<NSString *, YACMWeb *> *views;
static __weak WKWebView *wailsWeb;

static char *cs(NSString *s) { return (char *)(s ? s.UTF8String : ""); }

// ---- finding YACM's window ----

static WKWebView *findWeb(NSView *v) {
	if ([v isKindOfClass:[WKWebView class]] && ![v.identifier isEqualToString:kOurs]) return (WKWebView *)v;
	for (NSView *s in v.subviews) {
		WKWebView *w = findWeb(s);
		if (w) return w;
	}
	return nil;
}

static WKWebView *wailsView(void) {
	WKWebView *w = wailsWeb;
	if (w && w.window) return w;
	for (NSWindow *win in NSApp.windows) {
		w = findWeb(win.contentView);
		if (w) {
			wailsWeb = w;
			return w;
		}
	}
	return nil;
}

// ---- certificates ----

static NSString *pemOf(NSData *der) {
	NSString *b64 = [der base64EncodedStringWithOptions:NSDataBase64Encoding64CharacterLineLength | NSDataBase64EncodingEndLineWithLineFeed];
	return [NSString stringWithFormat:@"-----BEGIN CERTIFICATE-----\n%@\n-----END CERTIFICATE-----\n", b64];
}

static NSData *derOf(const char *pem) {
	NSString *s = [NSString stringWithUTF8String:pem];
	NSRange a = [s rangeOfString:@"-----BEGIN CERTIFICATE-----"];
	NSRange b = [s rangeOfString:@"-----END CERTIFICATE-----"];
	if (a.location == NSNotFound || b.location == NSNotFound || b.location < NSMaxRange(a)) return nil;
	NSString *body = [s substringWithRange:NSMakeRange(NSMaxRange(a), b.location - NSMaxRange(a))];
	return [[NSData alloc] initWithBase64EncodedString:body options:NSDataBase64DecodingIgnoreUnknownCharacters];
}

static NSData *leafOf(SecTrustRef trust) {
	SecCertificateRef leaf = NULL;
	if (@available(macOS 12.0, *)) {
		CFArrayRef chain = SecTrustCopyCertificateChain(trust);
		if (chain && CFArrayGetCount(chain) > 0) leaf = (SecCertificateRef)CFRetain(CFArrayGetValueAtIndex(chain, 0));
		if (chain) CFRelease(chain);
	}
	if (!leaf) return nil;
	NSData *der = (__bridge_transfer NSData *)SecCertificateCopyData(leaf);
	CFRelease(leaf);
	return der;
}

// A UUID from the session's folder, so the same session finds its cookies.
static NSUUID *uuidOf(NSString *dir) {
	NSData *d = [dir dataUsingEncoding:NSUTF8StringEncoding];
	unsigned char h[CC_SHA256_DIGEST_LENGTH];
	CC_SHA256(d.bytes, (CC_LONG)d.length, h);
	h[6] = (h[6] & 0x0f) | 0x50; // version 5 style
	h[8] = (h[8] & 0x3f) | 0x80;
	return [[NSUUID alloc] initWithUUIDBytes:h];
}

@implementation YACMWeb

- (void)sendState {
	WKWebView *w = self.web;
	goWebState(cs(self.ident), cs(w.URL.absoluteString), cs(w.title), w.loading, w.canGoBack, w.canGoForward);
}

- (void)observeValueForKeyPath:(NSString *)keyPath ofObject:(id)object change:(NSDictionary *)change context:(void *)context {
	[self sendState];
}

- (void)apply {
	WKWebView *m = wailsView();
	if (!m || !self.visible || self.place.size.width < 1 || self.place.size.height < 1) {
		self.web.hidden = YES;
		return;
	}
	NSView *sup = m.superview;
	if (self.web.superview != sup) {
		[self.web removeFromSuperview];
		[sup addSubview:self.web positioned:NSWindowAbove relativeTo:m];
	}
	NSRect mf = m.frame, p = self.place;
	CGFloat y = sup.isFlipped ? mf.origin.y + p.origin.y : mf.origin.y + mf.size.height - p.origin.y - p.size.height;
	self.web.autoresizingMask = sup.isFlipped ? NSViewMaxYMargin : NSViewMinYMargin; // keep to the top
	self.web.frame = NSMakeRect(mf.origin.x + p.origin.x, y, p.size.width, p.size.height);
	self.web.hidden = NO;
}

// ---- navigation ----

- (void)failed:(NSError *)error {
	if ([error.domain isEqualToString:NSURLErrorDomain] && error.code == NSURLErrorCancelled) return;
	if (self.tlsAsked && [error.domain isEqualToString:NSURLErrorDomain] && error.code <= NSURLErrorSecureConnectionFailed && error.code >= NSURLErrorClientCertificateRequired) return;
	NSString *uri = error.userInfo[NSURLErrorFailingURLStringErrorKey] ?: self.web.URL.absoluteString;
	goWebError(cs(self.ident), cs(uri), cs(error.localizedDescription));
}

- (void)webView:(WKWebView *)webView didFailProvisionalNavigation:(WKNavigation *)navigation withError:(NSError *)error {
	[self failed:error];
}

- (void)webView:(WKWebView *)webView didFailNavigation:(WKNavigation *)navigation withError:(NSError *)error {
	[self failed:error];
}

- (void)webViewWebContentProcessDidTerminate:(WKWebView *)webView {
	goWebGone(cs(self.ident));
}

- (void)webView:(WKWebView *)webView
    didReceiveAuthenticationChallenge:(NSURLAuthenticationChallenge *)challenge
                    completionHandler:(void (^)(NSURLSessionAuthChallengeDisposition, NSURLCredential *))completionHandler {
	NSURLProtectionSpace *space = challenge.protectionSpace;
	NSString *method = space.authenticationMethod;
	if ([method isEqualToString:NSURLAuthenticationMethodServerTrust]) {
		SecTrustRef trust = space.serverTrust;
		if (!trust || SecTrustEvaluateWithError(trust, NULL)) {
			completionHandler(NSURLSessionAuthChallengePerformDefaultHandling, nil);
			return;
		}
		NSData *der = leafOf(trust);
		NSData *ok = self.allowed[space.host];
		if (der && ok && [der isEqualToData:ok]) {
			completionHandler(NSURLSessionAuthChallengeUseCredential, [NSURLCredential credentialForTrust:trust]);
			return;
		}
		completionHandler(NSURLSessionAuthChallengeCancelAuthenticationChallenge, nil);
		if (der) {
			self.tlsAsked = YES;
			NSString *uri = [NSString stringWithFormat:@"%@://%@%@", space.protocol ?: @"https", space.host,
			                                           space.port && space.port != 443 ? [NSString stringWithFormat:@":%ld", (long)space.port] : @""];
			NSString *page = webView.URL.absoluteString;
			if (page && [page hasPrefix:uri]) uri = page;
			goWebTLS(cs(self.ident), cs(uri), cs(space.host), cs(pemOf(der)));
		}
		return;
	}
	if ([method isEqualToString:NSURLAuthenticationMethodHTTPBasic] || [method isEqualToString:NSURLAuthenticationMethodHTTPDigest] ||
	    [method isEqualToString:NSURLAuthenticationMethodNTLM] || [method isEqualToString:NSURLAuthenticationMethodDefault]) {
		char *user = NULL, *pass = NULL;
		if (goWebAuth(cs(self.ident), cs(space.host), space.isProxy, challenge.previousFailureCount > 0, &user, &pass)) {
			NSURLCredential *c = [NSURLCredential credentialWithUser:[NSString stringWithUTF8String:user]
			                                                password:[NSString stringWithUTF8String:pass]
			                                             persistence:NSURLCredentialPersistenceForSession];
			memset(pass, 0, strlen(pass));
			free(user);
			free(pass);
			completionHandler(NSURLSessionAuthChallengeUseCredential, c);
			return;
		}
	}
	completionHandler(NSURLSessionAuthChallengePerformDefaultHandling, nil);
}

// A link that opens a new window opens in the same view.
- (WKWebView *)webView:(WKWebView *)webView
    createWebViewWithConfiguration:(WKWebViewConfiguration *)configuration
               forNavigationAction:(WKNavigationAction *)navigationAction
                    windowFeatures:(WKWindowFeatures *)windowFeatures {
	if (navigationAction.request.URL) [webView loadRequest:navigationAction.request];
	return nil;
}

- (void)close {
	for (NSString *k in @[ @"URL", @"title", @"loading", @"canGoBack", @"canGoForward" ]) [self.web removeObserver:self forKeyPath:k];
	[self.web stopLoading];
	self.web.navigationDelegate = nil;
	self.web.UIDelegate = nil;
	[self.web removeFromSuperview];
	self.web = nil;
}

@end

// ---- calls from Go, run on the main queue ----

static void onMain(dispatch_block_t b) { dispatch_async(dispatch_get_main_queue(), b); }

static NSString *ns(const char *s) { return s ? [NSString stringWithUTF8String:s] : nil; }

void yacm_web_open(const char *cid, const char *curl, const char *cdir, const char *cproxy) {
	NSString *ident = ns(cid), *url = ns(curl), *dir = ns(cdir), *proxy = ns(cproxy);
	onMain(^{
		if (!views) views = [NSMutableDictionary dictionary];
		if (!wailsView()) {
			goWebError(cs(ident), cs(url), "YACM's window was not found");
			goWebGone(cs(ident));
			return;
		}
		WKWebViewConfiguration *cfg = [[WKWebViewConfiguration alloc] init];
		WKWebsiteDataStore *store = nil;
		if (@available(macOS 14.0, *)) {
			store = [WKWebsiteDataStore dataStoreForIdentifier:uuidOf(dir)];
			if (proxy.length) {
				NSURL *u = [NSURL URLWithString:proxy];
				nw_endpoint_t ep = nw_endpoint_create_host(u.host.UTF8String, [u.port stringValue].UTF8String);
				nw_proxy_config_t pc = [u.scheme hasPrefix:@"socks"] ? nw_proxy_config_create_socksv5(ep) : nw_proxy_config_create_http_connect(ep, NULL);
				store.proxyConfigurations = @[ pc ];
			}
		} else {
			if (proxy.length) {
				goWebError(cs(ident), cs(url), "web pages through jump hosts or a proxy need macOS 14 or newer");
				goWebGone(cs(ident));
				return;
			}
			store = [WKWebsiteDataStore nonPersistentDataStore];
		}
		cfg.websiteDataStore = store;
		cfg.preferences.javaScriptCanOpenWindowsAutomatically = NO;
		YACMWeb *v = [[YACMWeb alloc] init];
		v.ident = ident;
		v.allowed = [NSMutableDictionary dictionary];
		v.web = [[WKWebView alloc] initWithFrame:NSMakeRect(0, 0, 1, 1) configuration:cfg];
		v.web.identifier = kOurs;
		v.web.hidden = YES;
		v.web.navigationDelegate = v;
		v.web.UIDelegate = v;
		for (NSString *k in @[ @"URL", @"title", @"loading", @"canGoBack", @"canGoForward" ]) [v.web addObserver:v forKeyPath:k options:0 context:NULL];
		views[ident] = v;
		[v apply];
		NSURL *u = [NSURL URLWithString:url];
		if (u) [v.web loadRequest:[NSURLRequest requestWithURL:u]];
	});
}

void yacm_web_place(const char *cid, int x, int y, int w, int h, int visible) {
	NSString *ident = ns(cid);
	onMain(^{
		YACMWeb *v = views[ident];
		if (!v) return;
		v.place = NSMakeRect(x, y, w, h);
		v.visible = visible != 0;
		[v apply];
	});
}

void yacm_web_navigate(const char *cid, const char *caction, const char *curi) {
	NSString *ident = ns(cid), *action = ns(caction), *uri = ns(curi);
	onMain(^{
		YACMWeb *v = views[ident];
		if (!v) return;
		if ([action isEqualToString:@"back"]) [v.web goBack];
		else if ([action isEqualToString:@"forward"]) [v.web goForward];
		else if ([action isEqualToString:@"reload"]) [v.web reload];
		else if ([action isEqualToString:@"stop"]) [v.web stopLoading];
		else if ([action isEqualToString:@"focus"]) [v.web.window makeFirstResponder:v.web];
		else if ([action isEqualToString:@"load"] && uri.length) {
			NSURL *u = [NSURL URLWithString:uri];
			if (u) [v.web loadRequest:[NSURLRequest requestWithURL:u]];
		}
	});
}

void yacm_web_eval(const char *cid, const char *cscript) {
	NSString *ident = ns(cid), *script = ns(cscript);
	onMain(^{
		YACMWeb *v = views[ident];
		if (v) [v.web evaluateJavaScript:script completionHandler:nil];
	});
}

void yacm_web_allow(const char *cid, const char *chost, const char *cpem, const char *curi) {
	NSString *ident = ns(cid), *host = ns(chost), *uri = ns(curi);
	NSData *der = derOf(cpem);
	onMain(^{
		YACMWeb *v = views[ident];
		if (!v) return;
		if (der && host) v.allowed[host] = der;
		v.tlsAsked = NO;
		NSURL *u = [NSURL URLWithString:uri];
		if (u) [v.web loadRequest:[NSURLRequest requestWithURL:u]];
	});
}

void yacm_web_close(const char *cid) {
	NSString *ident = ns(cid);
	onMain(^{
		YACMWeb *v = views[ident];
		if (!v) return;
		[views removeObjectForKey:ident];
		[v close];
	});
}
