//go:build darwin

package main

/*
#cgo CFLAGS: -x objective-c -fblocks
#cgo LDFLAGS: -framework Cocoa -framework WebKit
#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#import <dispatch/dispatch.h>

// 在 NSView 层级里递归查找 WKWebView（Wails 不公开 webview 指针，只能从窗口上找）
static WKWebView *orinFindWebView(NSView *view) {
	if ([view isKindOfClass:[WKWebView class]]) {
		return (WKWebView *)view;
	}
	for (NSView *subview in [view subviews]) {
		WKWebView *found = orinFindWebView(subview);
		if (found != nil) {
			return found;
		}
	}
	return nil;
}

// 设置 WKWebView 的"页面之下"背景色。WKWebView 默认底色是白的，
// 网页首帧绘制之前会露出一整块白色；Wails 在 macOS 上只设置了 nsWindow 的
// 背景色，没有设置 webview 的背景色（Windows 上两者都设了，所以 Windows 不会白闪）。
void orinSetWebviewBackground(void *nsWindow, int r, int g, int b) {
	NSWindow *window = (NSWindow *)nsWindow;
	if (window == nil) {
		return;
	}
	NSColor *colour = [[NSColor colorWithRed:r / 255.0 green:g / 255.0 blue:b / 255.0 alpha:1.0] retain];
	[window retain];
	// 切到主线程再改 AppKit 属性；没有 ARC，需要手动配对 release
	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			WKWebView *webView = orinFindWebView([window contentView]);
			if (webView != nil) {
				// WKWebView 自带一层不透明白底，页面首帧绘制前会整块白闪；
				// 关掉这层底，让它透明，露出 nsWindow 的主题底色（Wails 已按
				// 配置主题设置好）。页面本身有各自的背景色，绘制后没有任何差异。
				@try {
					[webView setValue:@NO forKey:@"drawsBackground"];
				} @catch (NSException *exception) {
				}
				webView.underPageBackgroundColor = colour;
			}
			[window release];
			[colour release];
		}
	});
}
*/
import "C"

import (
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// setWebviewBackgroundColour 让 webview 在网页首帧绘制之前就显示主题底色，
// 避免深色主题启动时先闪一块白色。
func setWebviewBackgroundColour(w *application.WebviewWindow, colour application.RGBA) {
	if w == nil {
		return
	}
	native := w.NativeWindow()
	if native == nil {
		return
	}
	C.orinSetWebviewBackground(unsafe.Pointer(native), C.int(colour.Red), C.int(colour.Green), C.int(colour.Blue))
}
