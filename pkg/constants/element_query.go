package constants

const (
	ElementRelationSelf       = "SELF"
	ElementRelationChild      = "CHILD"
	ElementRelationDescendant = "DESCENDANT"
	ElementOperatorEqual      = "EQ"
	ElementOperatorContains   = "CONTAINS"
	ElementOperatorStartsWith = "STARTS_WITH"
	ElementOperatorEndsWith   = "ENDS_WITH"
	ElementMatchFirst         = "FIRST"
	ElementMatchRequireUnique = "REQUIRE_UNIQUE"
	ElementTargetSelf         = "SELF"
	ElementTargetQuery        = "QUERY"
	ElementOperandNamePattern = `^[a-z][a-zA-Z0-9_]{0,99}$`
)

const (
	ElementResourceID         = "resourceId"
	ElementClassName          = "className"
	ElementPackageName        = "packageName"
	ElementText               = "text"
	ElementContentDescription = "contentDescription"
	ElementEnabled            = "enabled"
	ElementClickable          = "clickable"
	ElementLongClickable      = "longClickable"
	ElementCheckable          = "checkable"
	ElementChecked            = "checked"
	ElementSelected           = "selected"
	ElementScrollable         = "scrollable"
)

const (
	ElementContainerNotFound = "ELEMENT_CONTAINER_NOT_FOUND"
	ElementAmbiguous         = "ELEMENT_AMBIGUOUS"
	ElementTargetNotFound    = "ELEMENT_TARGET_NOT_FOUND"
)

const (
	FindElementNodeType              = "android.find_element"
	FindElementMinimumRuntimeVersion = "0.4.0"
	ElementNotFound                  = "ELEMENT_NOT_FOUND"
	ElementDirectionDown             = "DOWN"
	ElementDirectionUp               = "UP"
	ElementDirectionLeft             = "LEFT"
	ElementDirectionRight            = "RIGHT"
	ElementGestureInsetPercent       = 5
)
