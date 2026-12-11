package ui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"
)

func (m screenModel) handleKey(msg tea.KeyPressMsg) (screenModel, tea.Cmd) {
	action := m.keymap.actionFor(msg)
	if m.pendingSessionAction != sessionActionNone {
		if action == actionInterrupt {
			command := m.quit(context.Canceled)
			return m, command
		}
		return m, nil
	}
	if m.picker.active() {
		return m.handlePickerKey(msg)
	}
	if m.loginProvider != "" {
		return m.handleLoginKey(msg, action)
	}
	key := msg.Key()
	hasCtrl := key.Mod&tea.ModCtrl != 0
	if maintenance := m.maintenanceOperation(); maintenance.isMaintenance() {
		if action == actionInterrupt || action == actionCancel {
			if maintenance.cancel != nil {
				maintenance.cancel()
			}
			return m, nil
		}
		if maintenance.kind != operationCompaction {
			return m, nil
		}
		// Manual compaction does not use the composer, so it can collect the
		// next turn while the context summary is being prepared. Keep shortcuts
		// which would start another operation disabled until compaction finishes.
		if action == actionCycleScope || action == actionDeleteOrExit && strings.TrimSpace(m.composer.value()) == "" {
			return m, nil
		}
	}
	if m.skillSearch.visible() {
		switch {
		case action == actionCancel:
			m.skillSearch.dismissed = m.composer.value()
			m.skillSearch.active = false
			return m, nil
		case action == actionAcceptSuggestion || action == actionConfirm && m.skillSearch.query != "" && m.skillSearch.query != m.skillSearch.matches[m.skillSearch.index].Metadata.Name:
			m.acceptSkillSuggestion()
			return m, nil
		case !hasCtrl && isUpKey(msg):
			m.moveSkillSuggestion(-1)
			return m, nil
		case !hasCtrl && isDownKey(msg):
			m.moveSkillSuggestion(1)
			return m, nil
		}
	}

	switch {
	case action == actionDisplayCompact || action == actionDisplayDetailed || action == actionDisplayFull:
		// Legacy terminal encodings cannot distinguish Ctrl+digits safely. A
		// positive enhancement report makes these direct bindings unambiguous.
		if !m.keyboard.supportsKeyDisambiguation() {
			return m, nil
		}
		profile := DisplayCompact
		if action == actionDisplayDetailed {
			profile = DisplayDetailed
		} else if action == actionDisplayFull {
			profile = DisplayFull
		}
		m.switchTranscriptDisplayFromKey(profile)
		return m, nil
	case action == actionDisplayMore:
		m.shiftTranscriptDisplay(1)
		return m, nil
	case action == actionDisplayLess:
		m.shiftTranscriptDisplay(-1)
		return m, nil
	case action == actionInterrupt:
		if m.operation.isTurn() {
			m.cancelTurn()
			return m, nil
		}
		command := m.quit(nil)
		return m, command
	case action == actionCycleScope:
		command := m.startScopeSwitch(nextScope(m.agent.CurrentScope()))
		m.refreshTranscript()
		return m, command
	case action == actionDeleteOrExit:
		if !m.operation.isTurn() && strings.TrimSpace(m.composer.value()) == "" {
			command := m.quit(nil)
			return m, command
		}
		return m.updateInput(msg)
	case action == actionInsertNewline:
		m.composer.insertString("\n")
		m.syncCommandSuggestions()
		return m, nil
	case action == actionConfirm:
		return m.submitInput()
	case action == actionRestoreQueuedInput:
		if m.operation.acceptsQueuedInput() && m.composer.value() == "" {
			if input, ok := m.agent.PopQueuedInput(); ok {
				m.composer.setValue(input.Text)
				m.composer.cursorEnd()
				m.syncCommandSuggestions()
				m.addBlock(screenBlockSystem, "pending steer returned to editor")
				m.refreshTranscript()
			}
		}
		return m, nil
	case action == actionCancel:
		if m.modelContextSelection.uri != "" {
			m.cancelModelContextChoice()
			m.refreshTranscript()
			return m, nil
		}
		if m.pathPrompt != notFilesystemPath {
			m.closePathPrompt()
			return m, nil
		}
		if m.operation.isTurn() {
			m.cancelTurn()
		}
		return m, nil
	case m.composer.historyAtEnd() && m.commandSuggestionsVisible() && ((!hasCtrl && isUpKey(msg)) || action == actionHistoryPrevious):
		m.moveCommandSuggestion(-1)
		return m, nil
	case m.composer.historyAtEnd() && m.commandSuggestionsVisible() && ((!hasCtrl && isDownKey(msg)) || action == actionHistoryNext):
		m.moveCommandSuggestion(1)
		return m, nil
	case m.commandSuggestionsVisible() && action == actionAcceptSuggestion:
		m.composer.setValue(m.currentCommandSuggestion())
		m.composer.cursorEnd()
		m.syncCommandSuggestions()
		return m, nil
	case !hasCtrl && isUpKey(msg):
		if !m.composer.atFirstVisualLine() || (m.composer.historyAtEnd() && strings.TrimSpace(m.composer.value()) != "") {
			return m.updateInput(msg)
		}
		cmd := m.historyPrevious()
		return m, cmd
	case !hasCtrl && isDownKey(msg):
		if !m.composer.atLastVisualLine() {
			return m.updateInput(msg)
		}
		m.historyNext()
		return m, nil
	case action == actionHistoryPrevious:
		cmd := m.historyPrevious()
		return m, cmd
	case action == actionHistoryNext:
		m.historyNext()
		return m, nil
	default:
		if code, ok := editorControlCode(msg); ok {
			return m.updateInput(editorCtrlKey(code))
		}
	}
	return m.updateInput(msg)
}

func (m screenModel) updateInput(msg tea.Msg) (screenModel, tea.Cmd) {
	if m.pendingSessionAction != sessionActionNone {
		return m, nil
	}
	// Paste and editor messages bypass handleKey. An operation without an
	// editor must not collect hidden input, including a repeated credential paste.
	if maintenance := m.maintenanceOperation(); maintenance.isMaintenance() && maintenance.kind != operationCompaction {
		return m, nil
	}
	var cmd tea.Cmd
	if m.loginProvider != "" {
		m.secret, cmd = m.secret.Update(msg)
	} else {
		cmd = m.composer.update(msg)
		m.syncCommandSuggestions()
	}
	return m, cmd
}

func (m screenModel) handleLoginKey(message tea.KeyPressMsg, action actionID) (screenModel, tea.Cmd) {
	switch action {
	case actionCancel:
		returnPicker := m.loginReturn
		m.cancelLogin()
		if returnPicker.active() {
			m.picker = returnPicker
			return m, nil
		}
		m.addBlock(screenBlockSystem, "login cancelled")
		m.refreshTranscript()
		return m, nil
	case actionInterrupt:
		m.cancelLogin()
		m.addBlock(screenBlockSystem, "login cancelled")
		m.refreshTranscript()
		return m, nil
	case actionConfirm:
		return m.submitInput()
	default:
		return m.updateInput(message)
	}
}

func editorCtrlKey(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Mod: tea.ModCtrl, Code: code, BaseCode: code}
}

func (m screenModel) submitInput() (screenModel, tea.Cmd) {
	input := m.selectedInput()
	if m.loginProvider != "" {
		if m.browserLogin != nil {
			if err := m.browserLogin.SubmitRedirect(input); err != nil {
				m.addBlock(screenBlockError, "login: "+err.Error())
			} else {
				m.addBlock(screenBlockSystem, "completing browser login…")
			}
			m.secret.Reset()
			m.refreshTranscript()
			return m, nil
		}
		provider := m.loginProvider
		pending := m.loginSelection
		if input == "" {
			m.cancelLogin()
			m.addBlock(screenBlockError, "login: API key is required")
		} else {
			client := m.agent
			command := m.startCredentialUpdate(provider, false, pending, func(ctx context.Context) error {
				return client.Login(ctx, provider, input)
			})
			m.refreshTranscript()
			return m, command
		}
		m.refreshTranscript()
		return m, nil
	}
	if m.modelContextSelection.uri != "" {
		selection := m.modelContextSelection
		contextWindow, err := parseModelTokenCount(input)
		if err != nil {
			m.addBlock(screenBlockError, "model: "+err.Error())
			m.refreshTranscript()
			return m, nil
		}
		m.modelContextSelection = modelSelection{}
		m.composer.reset()
		m.syncCommandSuggestions()
		selection.contextWindow = contextWindow
		command := m.selectModel(selection, pickerState{})
		m.refreshTranscript()
		return m, command
	}
	if m.pathPrompt != notFilesystemPath {
		kind := m.pathPrompt
		m.pathPrompt = notFilesystemPath
		m.pathCompletion.reset()
		m.composer.reset()
		m.syncCommandSuggestions()
		if input == "" {
			// An empty line is the other way out of the prompt.
			m.openScopePicker()
			return m, nil
		}
		command := m.startFilesystemPathAddition(kind, input)
		m.refreshTranscript()
		return m, command
	}
	if input == "" {
		return m, nil
	}
	if command, handled := m.dispatchCommand(input); handled {
		return m, command
	}
	if m.operation.acceptsQueuedInput() && strings.HasPrefix(input, "!") {
		m.addBlock(screenBlockError, "shell escapes are unavailable while Skot is working; wait or cancel the current operation")
		m.refreshTranscript()
		return m, nil
	}
	if command, private, shell := shellEscapeCommand(input); shell {
		if command == "" {
			m.addBlock(screenBlockError, "shell command is required")
			m.refreshTranscript()
			return m, nil
		}
		m.composer.reset()
		if private {
			m.composer.resetHistoryCursor()
		} else {
			m.composer.remember(input)
		}
		cmd := m.startShell(command, private)
		m.refreshTranscript()
		return m, cmd
	}

	prepared, err := m.agent.PrepareInput(input)
	if err != nil {
		m.addBlock(screenBlockError, err.Error())
		m.refreshTranscript()
		return m, nil
	}
	m.composer.reset()
	m.composer.remember(input)
	m.syncCommandSuggestions()
	if m.operation.acceptsQueuedInput() {
		if err := m.agent.QueueUserInput(prepared); err != nil {
			m.addBlock(screenBlockError, "queue input: "+err.Error())
			m.composer.setValue(input)
			m.composer.cursorEnd()
		}
		m.refreshTranscript()
		return m, nil
	}

	m.addUserBlock(input, prepared.InstructionReferences())
	cmd := m.startTurn(prepared)
	m.refreshTranscript()
	return m, cmd
}

func (m *screenModel) cancelLogin() {
	if m.browserLogin != nil {
		m.browserLogin.Close()
		m.browserLogin = nil
	}
	m.loginProvider = ""
	m.loginSelection = modelSelection{}
	m.loginReturn = pickerState{}
	m.secret.Reset()
	m.syncCommandSuggestions()
}

func shellEscapeCommand(input string) (command string, private, shell bool) {
	input = strings.TrimSpace(input)
	if !strings.HasPrefix(input, "!") {
		return "", false, false
	}
	private = strings.HasPrefix(input, "!!")
	prefix := "!"
	if private {
		prefix = "!!"
	}
	return strings.TrimSpace(strings.TrimPrefix(input, prefix)), private, true
}

func shellCommandDisplay(command string, private bool) string {
	if private {
		return "!! " + compactCommand(command, 180)
	}
	return "$ " + compactCommand(command, 180)
}

func (m *screenModel) cancelTurn() {
	if m.operation.cancel != nil {
		m.operation.cancel()
	}
	m.addBlock(screenBlockSystem, "cancelling current turn")
	m.refreshTranscript()
}

func (m screenModel) canRecallPromptHistory() bool {
	if m.pendingSessionAction != sessionActionNone ||
		m.picker.active() ||
		m.loginProvider != "" ||
		m.pathPrompt != notFilesystemPath ||
		m.modelContextSelection.uri != "" ||
		m.skillSearch.visible() {
		return false
	}
	maintenance := m.maintenanceOperation()
	return !maintenance.isMaintenance() || maintenance.kind == operationCompaction
}

func (m *screenModel) historyPrevious() tea.Cmd {
	if !m.canRecallPromptHistory() {
		return nil
	}
	if m.composer.historyPrevious() {
		m.syncCommandSuggestions()
		return nil
	}
	if len(m.composer.history) >= promptHistoryLimit {
		return nil
	}
	switch m.promptHistory {
	case promptHistoryIdle:
		m.promptHistory = promptHistoryLoadingAndRecall
		return m.loadWorkspacePromptHistory()
	case promptHistoryLoading:
		m.promptHistory = promptHistoryLoadingAndRecall
	}
	return nil
}

func (m *screenModel) historyNext() {
	if !m.canRecallPromptHistory() {
		return
	}
	if m.composer.historyNext() {
		m.syncCommandSuggestions()
	}
}
