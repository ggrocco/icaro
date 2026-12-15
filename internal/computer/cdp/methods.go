package cdp

// methods are the only commands the client sends (ADR 0054): what the
// browser tools need, and nothing that runs a script in a page's main
// world. Runtime.callFunctionOn runs only on objects the tools resolved
// in an isolated world. A method missing here is refused before it is
// sent, so adding one is a reviewed change.
var methods = map[string]bool{
	// Tabs.
	"Target.getTargets":         true,
	"Target.getTargetInfo":      true,
	"Target.createTarget":       true,
	"Target.closeTarget":        true,
	"Target.activateTarget":     true,
	"Target.attachToTarget":     true,
	"Target.detachFromTarget":   true,
	"Target.setAutoAttach":      true,
	"Target.setDiscoverTargets": true,
	// Pages.
	"Page.enable":                        true,
	"Page.navigate":                      true,
	"Page.reload":                        true,
	"Page.getNavigationHistory":          true,
	"Page.navigateToHistoryEntry":        true,
	"Page.getFrameTree":                  true,
	"Page.getLayoutMetrics":              true,
	"Page.setLifecycleEventsEnabled":     true,
	"Page.createIsolatedWorld":           true,
	"Page.handleJavaScriptDialog":        true,
	"Page.setInterceptFileChooserDialog": true,
	"Page.bringToFront":                  true,
	"Page.captureScreenshot":             true,
	"Page.startScreencast":               true,
	"Page.stopScreencast":                true,
	"Page.screencastFrameAck":            true,
	// The browser, and where downloads go.
	"Browser.getVersion":          true,
	"Browser.setDownloadBehavior": true,
	"Browser.cancelDownload":      true,
	// Elements, frames and files.
	"DOM.enable":                 true,
	"DOM.getDocument":            true,
	"DOM.describeNode":           true,
	"DOM.resolveNode":            true,
	"DOM.getBoxModel":            true,
	"DOM.getContentQuads":        true,
	"DOM.scrollIntoViewIfNeeded": true,
	"DOM.getNodeForLocation":     true,
	"DOM.getFrameOwner":          true,
	"DOM.focus":                  true,
	"DOM.setFileInputFiles":      true,
	// Snapshots.
	"Accessibility.enable":           true,
	"Accessibility.getFullAXTree":    true,
	"Accessibility.getPartialAXTree": true,
	// Trusted input.
	"Input.dispatchMouseEvent": true,
	"Input.dispatchKeyEvent":   true,
	"Input.insertText":         true,
	// Checks in an isolated world.
	"Runtime.callFunctionOn":     true,
	"Runtime.releaseObject":      true,
	"Runtime.releaseObjectGroup": true,
	// Protected entry (ADR 0055).
	"Fetch.enable":          true,
	"Fetch.disable":         true,
	"Fetch.continueRequest": true,
	"Fetch.failRequest":     true,
	"Fetch.fulfillRequest":  true,
}

// Allowed reports whether the client sends method.
func Allowed(method string) bool { return methods[method] }
