package components

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// DialogType defines the type of dialog.
type DialogType int

const (
	DialogModal DialogType = 1 // Modal dialog, intercepts all events
)

// Design tokens — overlay background color.
// Color "234" is a very dark blue-gray (nearly black) used for dialog overlay masks.
const dialogOverlayBg = "234"

// Dialog is a dialog component interface.
type Dialog interface {
	Component
	ID() string
	Type() DialogType
}

// DialogStack manages a stack of dialogs.
// The last element in the slice is the top of the stack (most recently added).
type DialogStack struct {
	dialogs      []Dialog
	overlayStyle lipgloss.Style // cached overlay background style
}

// NewDialogStack creates an empty DialogStack with the default overlay style.
func NewDialogStack() *DialogStack {
	return &DialogStack{
		dialogs:      make([]Dialog, 0),
		overlayStyle: lipgloss.NewStyle().Background(lipgloss.Color(dialogOverlayBg)),
	}
}

// Len returns the number of dialogs in the stack.
func (ds *DialogStack) Len() int {
	return len(ds.dialogs)
}

// IsEmpty reports whether the stack is empty.
func (ds *DialogStack) IsEmpty() bool {
	return len(ds.dialogs) == 0
}

// Push adds a dialog to the top of the stack.
func (ds *DialogStack) Push(d Dialog) {
	ds.dialogs = append(ds.dialogs, d)
}

// Pop removes and returns the top dialog from the stack.
// Returns nil if the stack is empty.
func (ds *DialogStack) Pop() Dialog {
	if len(ds.dialogs) == 0 {
		return nil
	}
	d := ds.dialogs[len(ds.dialogs)-1]
	ds.dialogs = ds.dialogs[:len(ds.dialogs)-1]
	return d
}

// SetBounds 把新的终端尺寸广播给栈内每个对话框。
//
// 对话框的 width/height 是入栈前由调用方 SetBounds 一次性快照的（组件自己不读
// 终端尺寸，见各 dialog 的 View），所以终端 resize 时没人重设就会一直用旧值：
// 高度预算与列宽都从它推导，终端变小会溢出/截断，变大会白留空档，必须重开面板
// 才生效。这里统一广播，调用方只需在拿到新尺寸时调一次。
//
// 之所以不做类型断言：Dialog 内嵌 Component，SetBounds 本就在契约里，栈内任何
// 对话框都必须实现它 —— 遍历即可，没有"不支持的对话框"这种分支要照顾。
func (ds *DialogStack) SetBounds(width, height int) {
	for _, d := range ds.dialogs {
		if d == nil {
			continue
		}
		d.SetBounds(width, height)
	}
}

// Top returns the top dialog without removing it.
// Returns nil if the stack is empty.
func (ds *DialogStack) Top() Dialog {
	if len(ds.dialogs) == 0 {
		return nil
	}
	return ds.dialogs[len(ds.dialogs)-1]
}

// CloseDialog finds and removes the dialog with the given ID.
// Returns true if the dialog was found and removed, false otherwise.
func (ds *DialogStack) CloseDialog(id string) bool {
	for i, d := range ds.dialogs {
		if d.ID() == id {
			ds.dialogs = append(ds.dialogs[:i], ds.dialogs[i+1:]...)
			return true
		}
	}
	return false
}

// ReplaceTop replaces the top dialog on the stack with a new one.
// Returns false if the stack is empty, true otherwise.
func (ds *DialogStack) ReplaceTop(d Dialog) bool {
	if len(ds.dialogs) == 0 {
		return false
	}
	ds.dialogs[len(ds.dialogs)-1] = d
	return true
}

// Update routes the message to the top dialog.
// Returns the Cmd from the top dialog, or nil if the stack is empty.
func (ds *DialogStack) Update(msg tea.Msg) (tea.Cmd, Dialog) {
	if len(ds.dialogs) == 0 {
		return nil, nil
	}

	top := ds.dialogs[len(ds.dialogs)-1]
	if top == nil {
		return nil, nil
	}

	// Route message to top dialog
	newComp, cmd := top.Update(msg)
	if newComp != nil {
		// Cast back to Dialog if the component is a Dialog
		if dialog, ok := newComp.(Dialog); ok {
			ds.dialogs[len(ds.dialogs)-1] = dialog
		}
	}

	return cmd, top
}

// Overlay renders the overlay (background mask + dialogs stacked by z-index).
// Uses a dimmed dark background to separate dialog content from the main view.
func (ds *DialogStack) Overlay(maxWidth, maxHeight int) string {
	if len(ds.dialogs) == 0 {
		return ""
	}

	// Collect visible dialog views
	var dialogViews []string
	for _, d := range ds.dialogs {
		if d == nil || !d.IsVisible() {
			continue
		}
		content := d.View()
		if content != "" {
			dialogViews = append(dialogViews, content)
		}
	}

	if len(dialogViews) == 0 {
		return ""
	}

	dialogsContent := strings.Join(dialogViews, "\n")

	// Place dialogs centered with dimmed overlay
	// overlayStyle is the cached lipgloss.Style with the background color
	result := lipgloss.Place(maxWidth, maxHeight,
		lipgloss.Center, lipgloss.Center,
		dialogsContent,
		lipgloss.WithWhitespaceStyle(ds.overlayStyle),
	)

	return result
}
