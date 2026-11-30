// Copyright 2026 by moshix. All rights reserved.

// macOS window: a Cocoa NSWindow holding a WKWebView (the system web
// engine, not a browser) that shows the terminal page served on loopback.
//
// Shutdown path: closing the window (red button, Cmd-W) and Quit (Cmd-Q)
// do not end the process here. They stop the NSApp run loop so that
// ib_run_window returns to Go, which then shuts the server down cleanly.
// That is why applicationShouldTerminate: answers NSTerminateCancel
// (except at logout / shut down, which must not be held up).
//
// IND$FILE file transfer needs two things a bare WKWebView does not do:
// a blob: link with a download attribute (Receive) becomes a WKDownload
// saved where the user picks in a save panel, and <input type=file>
// (Send) gets an NSOpenPanel. Both were ported from ../tsu's appweb3270.

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#include "window.h"

// stopRunLoop ends [NSApp run]. stop: only takes effect after the next
// event is handled, so an empty application-defined event is posted to
// wake the loop at once.
static void stopRunLoop(void) {
	[NSApp stop:nil];
	NSEvent *wake = [NSEvent otherEventWithType:NSEventTypeApplicationDefined
		location:NSZeroPoint modifierFlags:0 timestamp:0 windowNumber:0
		context:nil subtype:0 data1:0 data2:0];
	[NSApp postEvent:wake atStart:YES];
}

@interface IBAppDelegate : NSObject <NSApplicationDelegate, NSWindowDelegate,
	WKNavigationDelegate, WKUIDelegate, WKDownloadDelegate>
@property(copy) NSString *origin; // scheme://host:port of the page
@property(weak) NSWindow *window; // the terminal window (sheets go there)
@end

@implementation IBAppDelegate

- (NSApplicationTerminateReply)applicationShouldTerminate:(NSApplication *)app {
	// Logout, restart and shut down send a quit event with a reason; a
	// Cancel there would show "IBM3483 cancelled logout", so the
	// process just ends (nothing on disk needs a clean shutdown).
	NSAppleEventDescriptor *ev =
		[[NSAppleEventManager sharedAppleEventManager] currentAppleEvent];
	if ([ev attributeDescriptorForKeyword:kAEQuitReason] != nil) {
		return NSTerminateNow;
	}
	stopRunLoop();
	return NSTerminateCancel; // Go exits once ib_run_window returns
}

- (void)windowWillClose:(NSNotification *)note {
	stopRunLoop();
}

// isOwnPage: only the terminal's own server is shown in the window.
- (BOOL)isOwnPage:(NSURL *)url {
	if (url == nil || url.host == nil) {
		return NO;
	}
	NSString *o = [NSString stringWithFormat:@"%@://%@:%@", url.scheme,
		url.host, url.port];
	return [o isEqualToString:self.origin];
}

// Links to anything but our own server open in the default browser
// instead of replacing the terminal in this window.
- (void)webView:(WKWebView *)wv
	decidePolicyForNavigationAction:(WKNavigationAction *)action
	decisionHandler:(void (^)(WKNavigationActionPolicy))decide {
	NSURL *url = action.request.URL;
	// <a download> (file transfer Receive builds a blob: URL and clicks
	// such a link). WebKit marks these with shouldPerformDownload.
	if (@available(macOS 11.3, *)) {
		if (action.shouldPerformDownload) {
			if ([url.scheme isEqualToString:@"blob"] || [self isOwnPage:url]) {
				decide(WKNavigationActionPolicyDownload);
			} else {
				decide(WKNavigationActionPolicyCancel);
			}
			return;
		}
	}
	// blob: and data: are never navigated to: the terminal page would be
	// replaced (before macOS 11.3 there is no download API at all)
	if ([url.scheme isEqualToString:@"blob"] || [url.scheme isEqualToString:@"data"]) {
		decide(WKNavigationActionPolicyCancel);
		return;
	}
	if ([self isOwnPage:url] || [url.scheme isEqualToString:@"about"]) {
		decide(WKNavigationActionPolicyAllow);
		return;
	}
	if ([url.scheme isEqualToString:@"http"] || [url.scheme isEqualToString:@"https"]) {
		[[NSWorkspace sharedWorkspace] openURL:url];
	}
	decide(WKNavigationActionPolicyCancel);
}

// window.open / target=_blank: same rule, never a second web view
- (WKWebView *)webView:(WKWebView *)wv
	createWebViewWithConfiguration:(WKWebViewConfiguration *)cfg
	forNavigationAction:(WKNavigationAction *)action
	windowFeatures:(WKWindowFeatures *)features {
	NSURL *url = action.request.URL;
	if ([url.scheme isEqualToString:@"http"] || [url.scheme isEqualToString:@"https"]) {
		[[NSWorkspace sharedWorkspace] openURL:url];
	}
	return nil;
}

// The web content process can be killed by the system (memory pressure);
// reloading reconnects the page to the still running server.
- (void)webViewWebContentProcessDidTerminate:(WKWebView *)wv {
	[wv reload];
}

// ── downloads (file transfer Receive) ───────────────────────────────────

- (void)webView:(WKWebView *)wv navigationAction:(WKNavigationAction *)action
	didBecomeDownload:(WKDownload *)download API_AVAILABLE(macos(11.3)) {
	download.delegate = self;
}

// Where a download goes: a save panel in ~/Downloads, prefilled with the
// name the page chose (its "Save as" field). WKDownload refuses an
// existing destination, so a file the user agreed to replace is removed
// first.
- (void)download:(WKDownload *)download
	decideDestinationUsingResponse:(NSURLResponse *)response
	suggestedFilename:(NSString *)name
	completionHandler:(void (^)(NSURL *))done API_AVAILABLE(macos(11.3)) {
	NSSavePanel *panel = [NSSavePanel savePanel];
	panel.nameFieldStringValue = name.length > 0 ? name : @"download.bin";
	panel.directoryURL = [[NSFileManager defaultManager]
		URLsForDirectory:NSDownloadsDirectory inDomains:NSUserDomainMask].firstObject;
	panel.canCreateDirectories = YES;
	[panel beginSheetModalForWindow:self.window completionHandler:^(NSModalResponse r) {
		if (r != NSModalResponseOK || panel.URL == nil) {
			done(nil); // cancels the download
			return;
		}
		[[NSFileManager defaultManager] removeItemAtURL:panel.URL error:nil];
		done(panel.URL);
	}];
}

- (void)download:(WKDownload *)download didFailWithError:(NSError *)error
	resumeData:(NSData *)resumeData API_AVAILABLE(macos(11.3)) {
	// a download the user cancelled in the save panel also ends here
	if ([error.domain isEqualToString:NSURLErrorDomain] &&
		error.code == NSURLErrorCancelled) {
		return;
	}
	NSAlert *a = [NSAlert new];
	a.messageText = @"The download failed";
	a.informativeText = error.localizedDescription;
	[a beginSheetModalForWindow:self.window completionHandler:nil];
}

// ── <input type=file> (file transfer Send) ──────────────────────────────

- (void)webView:(WKWebView *)wv
	runOpenPanelWithParameters:(WKOpenPanelParameters *)params
	initiatedByFrame:(WKFrameInfo *)frame
	completionHandler:(void (^)(NSArray<NSURL *> *))done {
	NSOpenPanel *panel = [NSOpenPanel openPanel];
	panel.canChooseFiles = YES;
	panel.canChooseDirectories = params.allowsDirectories;
	panel.allowsMultipleSelection = params.allowsMultipleSelection;
	[panel beginSheetModalForWindow:self.window completionHandler:^(NSModalResponse r) {
		done(r == NSModalResponseOK ? panel.URLs : nil);
	}];
}

@end

// addItem appends a menu item; key "" means no shortcut.
static NSMenuItem *addItem(NSMenu *m, NSString *title, SEL action, NSString *key) {
	return [m addItemWithTitle:title action:action keyEquivalent:key];
}

// addMenu puts menu m into the menu bar.
static void addMenu(NSMenu *bar, NSMenu *m) {
	NSMenuItem *top = [NSMenuItem new];
	top.submenu = m;
	[bar addItem:top];
}

// buildMenus installs the standard menu bar. The Edit menu is not
// decoration: without Copy/Paste items WKWebView gets no copy:/paste:
// actions, so Cmd-C/Cmd-V would not reach the terminal page.
static void buildMenus(NSString *name) {
	NSMenu *bar = [NSMenu new];

	NSMenu *app = [[NSMenu alloc] initWithTitle:name];
	addItem(app, [@"About " stringByAppendingString:name],
		@selector(orderFrontStandardAboutPanel:), @"");
	[app addItem:[NSMenuItem separatorItem]];
	addItem(app, [@"Hide " stringByAppendingString:name], @selector(hide:), @"h");
	NSMenuItem *others = addItem(app, @"Hide Others",
		@selector(hideOtherApplications:), @"h");
	others.keyEquivalentModifierMask = NSEventModifierFlagCommand | NSEventModifierFlagOption;
	addItem(app, @"Show All", @selector(unhideAllApplications:), @"");
	[app addItem:[NSMenuItem separatorItem]];
	addItem(app, [@"Quit " stringByAppendingString:name], @selector(terminate:), @"q");
	addMenu(bar, app);

	NSMenu *edit = [[NSMenu alloc] initWithTitle:@"Edit"];
	addItem(edit, @"Cut", @selector(cut:), @"x");
	addItem(edit, @"Copy", @selector(copy:), @"c");
	addItem(edit, @"Paste", @selector(paste:), @"v");
	addItem(edit, @"Select All", @selector(selectAll:), @"a");
	addMenu(bar, edit);

	NSMenu *win = [[NSMenu alloc] initWithTitle:@"Window"];
	addItem(win, @"Minimize", @selector(performMiniaturize:), @"m");
	addItem(win, @"Zoom", @selector(performZoom:), @"");
	NSMenuItem *full = addItem(win, @"Enter Full Screen", @selector(toggleFullScreen:), @"f");
	full.keyEquivalentModifierMask = NSEventModifierFlagCommand | NSEventModifierFlagControl;
	[win addItem:[NSMenuItem separatorItem]];
	addItem(win, @"Close", @selector(performClose:), @"w");
	addMenu(bar, win);

	NSApp.mainMenu = bar;
	NSApp.windowsMenu = win;
}

// startApp makes this process a regular app with a Dock icon and a menu
// bar, also when it runs as a bare binary outside an .app bundle.
//
// name is what the Dock and the menu bar call the app. Inside the .app it
// comes from Info.plist, but a bare binary has none and macOS would show
// its (cut short) file name, "appweb". The name is put into the main
// bundle's info dictionary before NSApplication reads it; that dictionary
// is mutable at run time although declared immutable.
static void startApp(NSString *name) {
	NSMutableDictionary *info =
		(NSMutableDictionary *)[[NSBundle mainBundle] infoDictionary];
	if (info[@"CFBundleName"] == nil) { // keep the .app's own name
		info[@"CFBundleName"] = name;
	}
	[NSProcessInfo processInfo].processName = name;
	[NSApplication sharedApplication];
	[NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
}

static void activate(void) {
	if (@available(macOS 14.0, *)) {
		[NSApp activate];
	} else {
		[NSApp activateIgnoringOtherApps:YES];
	}
}

int ib_run_window(const char *url, const char *title, int w, int h) {
	@autoreleasepool {
		NSString *name = [NSString stringWithUTF8String:title];
		startApp(name);
		NSURL *u = [NSURL URLWithString:[NSString stringWithUTF8String:url]];
		IBAppDelegate *del = [IBAppDelegate new];
		del.origin = [NSString stringWithFormat:@"%@://%@:%@", u.scheme, u.host, u.port];
		NSApp.delegate = del;
		buildMenus(name);

		NSWindowStyleMask style = NSWindowStyleMaskTitled | NSWindowStyleMaskClosable |
			NSWindowStyleMaskMiniaturizable | NSWindowStyleMaskResizable;
		NSWindow *win = [[NSWindow alloc] initWithContentRect:NSMakeRect(0, 0, w, h)
			styleMask:style backing:NSBackingStoreBuffered defer:NO];
		win.title = name;
		win.delegate = del;
		del.window = win;
		win.releasedWhenClosed = NO;
		win.collectionBehavior |= NSWindowCollectionBehaviorFullScreenPrimary;
		win.contentMinSize = NSMakeSize(480, 360);
		[win center];
		// restores the size and place the user last gave the window
		[win setFrameAutosaveName:@"IBM3483TerminalWindow"];

		// The default (persistent) website data store keeps the page's
		// settings (cookies, localStorage) between runs.
		WKWebViewConfiguration *cfg = [WKWebViewConfiguration new];
		// key clicks and the bell may sound without a click first
		cfg.mediaTypesRequiringUserActionForPlayback = WKAudiovisualMediaTypeNone;
		WKWebView *wv = [[WKWebView alloc] initWithFrame:win.contentView.bounds
			configuration:cfg];
		wv.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
		wv.navigationDelegate = del;
		wv.UIDelegate = del;
		win.contentView = wv;
		[wv loadRequest:[NSURLRequest requestWithURL:u]];

		[win makeKeyAndOrderFront:nil];
		[win makeFirstResponder:wv];
		activate();
		[NSApp run]; // until stopRunLoop

		win.delegate = nil;
		[win orderOut:nil];
		[wv stopLoading];
	}
	return 0;
}

void ib_close_window(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		stopRunLoop();
	});
}

void ib_alert(const char *app, const char *title, const char *msg) {
	@autoreleasepool {
		startApp([NSString stringWithUTF8String:app]);
		activate();
		NSAlert *a = [NSAlert new];
		a.alertStyle = NSAlertStyleCritical;
		a.messageText = [NSString stringWithUTF8String:title];
		a.informativeText = [NSString stringWithUTF8String:msg];
		[a runModal];
	}
}
