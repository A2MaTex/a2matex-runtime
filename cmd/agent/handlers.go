package main

import (
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/callapi"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/checkelement"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/delay"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/end"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/finditem"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/inputtext"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/keyevent"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/launchapp"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/longpress"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/readtext"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/savereport"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/screenshot"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/setvariable"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/start"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/swipe"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/switcher"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/tap"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/nodecontract"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func newHandlerRegistry(catalog *nodecontract.Registry, dispatcher *adb.Dispatcher) (*registry.Registry, error) {
	keyEvents := keyevent.NewKeyEvents(dispatcher)
	return registry.New(catalog, []registry.Registration{
		{Type: constants.CallAPINodeType, RuntimeHandler: constants.CallAPINodeType, Run: callapi.Invoke},
		{Type: constants.SaveReportNodeType, RuntimeHandler: constants.SaveReportNodeType, Run: savereport.Invoke},
		{Type: "flow.start", RuntimeHandler: "flow.start", Run: start.Invoke},
		{Type: "flow.set_variable", RuntimeHandler: "flow.set_variable", Run: setvariable.Invoke},
		{Type: "flow.switch", RuntimeHandler: "flow.switch", Run: switcher.Invoke},
		{Type: "flow.end", RuntimeHandler: "flow.end", Run: end.Invoke},
		{Type: "flow.delay", RuntimeHandler: "flow.delay", Run: delay.Invoke},
		{Type: "android.tap", RuntimeHandler: "android.tap", Run: tap.NewTap(dispatcher).Invoke},
		{Type: "android.swipe", RuntimeHandler: "android.swipe", Run: swipe.NewSwipe(dispatcher).Invoke},
		{Type: "android.long_press", RuntimeHandler: "android.long_press", Run: longpress.NewLongPress(dispatcher).Invoke},
		{Type: "android.press_back", RuntimeHandler: "android.press_back", Run: keyEvents.PressBack},
		{Type: "android.press_home", RuntimeHandler: "android.press_home", Run: keyEvents.PressHome},
		{Type: "android.key_event", RuntimeHandler: "android.key_event", Run: keyEvents.Invoke},
		{Type: "android.launch_app", RuntimeHandler: "android.launch_app", Run: launchapp.NewLaunchApp(dispatcher).Invoke},
		{Type: "android.input_text", RuntimeHandler: "android.input_text", Run: inputtext.NewInputText(dispatcher).Invoke},
		{Type: "android.read_text", RuntimeHandler: "android.read_text", Run: readtext.NewReadText(dispatcher).Invoke},
		{Type: constants.FindItemNodeType, RuntimeHandler: constants.FindItemNodeType, Run: finditem.NewFindItem(dispatcher).Invoke},
		{Type: "android.check_element", RuntimeHandler: "android.check_element", Run: checkelement.NewCheckElement(dispatcher).Invoke},
		{Type: "android.screenshot", RuntimeHandler: "android.screenshot", Run: screenshot.NewScreenshot(dispatcher).Invoke},
	})
}
