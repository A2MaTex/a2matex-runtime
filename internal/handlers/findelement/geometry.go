package findelement

import (
	"image"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/elementquery"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func scrollCommand(container image.Rectangle, search elementquery.Search) (adb.SwipeCommand, error) {
	invalid := func() (adb.SwipeCommand, error) {
		return adb.SwipeCommand{}, failure("resolve_find_gesture", "gesture_geometry_invalid", constants.CommandInputUnsupported,
			"The selected container or gesture area is too small or out of range for this swipe. Adjust the container, area or distance.")
	}
	if container.Empty() {
		return invalid()
	}
	// Use wide arithmetic for percentages of Android's signed 32-bit bounds.
	c := container
	if a := search.GestureArea; a != nil {
		x := func(p int64) int { return c.Min.X + int(int64(c.Dx())*p/constants.MaxAndroidScreenPercent) }
		y := func(p int64) int { return c.Min.Y + int(int64(c.Dy())*p/constants.MaxAndroidScreenPercent) }
		container = image.Rectangle{Min: image.Pt(x(a.StartXPercent), y(a.StartYPercent)), Max: image.Pt(x(a.EndXPercent), y(a.EndYPercent))}.Intersect(c)
	}
	inset := func(size int) int {
		return max(1, int((int64(size)*constants.ElementGestureInsetPercent+constants.MaxAndroidScreenPercent-1)/constants.MaxAndroidScreenPercent))
	}
	left, right := container.Min.X+inset(container.Dx()), container.Max.X-inset(container.Dx())
	top, bottom := container.Min.Y+inset(container.Dy()), container.Max.Y-inset(container.Dy())
	if left >= right || top >= bottom {
		return invalid()
	}
	lo, hi, cross := top, bottom, left+(right-left)/2
	horizontal := search.Direction == constants.ElementDirectionLeft || search.Direction == constants.ElementDirectionRight
	if horizontal {
		lo, hi, cross = left, right, top+(bottom-top)/2
	}
	span := hi - lo - 1
	travel := int(int64(span) * search.DistancePercent / constants.MaxAndroidScreenPercent)
	if span < 1 || travel < 1 {
		return invalid()
	}
	a := lo + (span-travel)/2
	b := a + travel
	command := adb.SwipeCommand{StartX: cross, StartY: a, EndX: cross, EndY: b, DurationMS: int(search.DurationMS)}
	if horizontal {
		command.StartX, command.StartY, command.EndX, command.EndY = a, cross, b, cross
	}
	if search.Direction == constants.ElementDirectionDown || search.Direction == constants.ElementDirectionRight {
		command.StartX, command.EndX = command.EndX, command.StartX
		command.StartY, command.EndY = command.EndY, command.StartY
	}
	if !command.Valid() {
		return invalid()
	}
	return command, nil
}
