export default {
  qqReplyTemplates: {
    title: 'QQ bot',
    sessionChanged: 'Your login or account permissions changed. Private information has been cleared. Reopen this page to continue.',
    actor: 'Actor ID',
    templates: {
      title: 'Reply text', hint: 'Choose a reply, edit its text and preview the result, then save when ready. Unsaved changes stay on this page only.',
      syncHint: 'The shared menu and IQ replies normally sync within 60 seconds; a sync failure keeps the last valid text or defaults.',
      reload: 'Reload reply text', reloadConfirm: 'Reloading will discard unsaved drafts on this page and load the latest version.', confirmReload: 'Discard drafts and reload',
      loadFailed: 'Reply text could not be loaded. Retry to enable editing and saving.', conflict: 'Another administrator updated the reply text. Your drafts are preserved. Copy any text you need, then reload the latest version. No automatic overwrite or retry occurred.',
      saveFailed: 'The save did not complete. Check the guidance and retry. Reload to verify the current version.', saved: 'Reply text saved and applied.', rolledBack: 'The selected historical text was saved as a new revision.',
      category: 'Message category', allCategories: 'All categories', template: 'Reply scenario', text: 'Reply text', unsaved: 'Unsaved drafts', currentRevision: 'Revision {revision}',
      categories: { common: 'Shared menu', iq: 'IQ query' },
      length: 'Text length {length} / {max}', lengthSimple: 'Text length {length} / {max}', lengthHint: 'Bot replies can contain up to 2000 characters. Some emoji take more space.',
      variables: 'Automatically filled content', variableHint: 'The bot fills in text inside double braces. You do not need to enter its value. Click an item below to add it.',
      autoContentTitle: 'Automatically filled content', autoContentHint: 'All automatic content is optional. Remove it all or write your own text. Click an item below to insert it; repeated items are allowed.',
      editorHint: 'You control the whole reply: edit text, add notes or remove information such as times and groups. Content inside double braces is filled automatically; remove the braces too when deleting an item.',
      optionalContent: 'Optional', variableLimit: 'Up to {limit} characters', noVariables: 'This reply only needs ordinary text.', tooLong: 'A bot reply may exceed 2000 characters. Shorten the text before saving.',
      preview: 'Preview reply', fakePreview: 'Bot reply preview', previewHint: 'Uses sample data without sending a group message.', previewLength: 'Preview length {length} / {max}', previewLengthSimple: '{length} / {max} characters', previewFailed: 'Preview is temporarily unavailable. Click to retry.',
      livePreviewTitle: 'Bot reply preview', livePreviewHint: 'Updates as you edit and shows only the text or items you include. Groups and capture times use sample data; actual replies use the current real values.',
      previewPending: 'Preparing preview…', previewUpdating: 'Updating preview…', previewRetry: 'Retry preview', previewRefresh: 'Refresh preview', previewEmpty: 'Enter reply text to see how the bot will respond.', previewInvalid: 'Fix the reply text to see the preview.', previewBotName: 'Bot',
      unknownVariableDescription: 'The bot fills in this content automatically. Remove the whole item, including its double braces, if you do not need it.',
      variableInfo: {
        iq_commands: { label: 'IQ query commands', description: 'Shows model status query commands and a usage example.' },
        group_names: { label: 'Available group names', description: 'Lists the groups currently available for queries.' },
        usage_rules: { label: 'Usage instructions', description: 'Explains how to mention the bot and request group results.' },
        group_title: { label: 'Queried group', description: 'Inserts the group name requested in this query.' },
        captured_at: { label: 'Screenshot time', description: 'Inserts the actual time this screenshot was captured.' },
        timezone: { label: 'Time zone', description: 'Identifies the time zone used for the screenshot time.' },
        schedule_rules: { label: 'Automatic check schedule', description: 'Explains the automatic check interval and paused hours.' },
        query_rules: { label: 'Query explanation', description: 'Explains that the query uses existing results without running an extra model check.' },
        delivery_rules: { label: 'Screenshot delivery explanation', description: 'Explains whether screenshot or query result delivery can currently be confirmed.' },
      },
      validation: { unknownTemplate: 'This reply scenario is unavailable. Reload the reply text.', emptyTemplate: 'Enter some reply text first.', emptyRenderedText: 'This content does not produce any text to send. Add a sentence or choose different content.', invalidCharacter: 'The text contains an unsupported special character. Remove it and retry.', unknownVariable: 'This reply cannot fill in one of the labels. Add content from the items below.', malformedVariable: 'An automatic content label has incomplete double braces. Add it again from the items below.', tooLong: 'The bot reply may exceed 2000 characters. Shorten the ordinary text.', invalidTemplate: 'Check the automatically filled content in your reply and retry.' },
      restoreSelected: 'Reset this draft to default', restoreAll: 'Reset all drafts to defaults', save: 'Save and apply',
      history: 'Revision history', historyHint: 'Shows up to 50 recent revisions. Viewing history leaves drafts intact. Rollback needs confirmation and creates a new revision.', historyFailed: 'Revision history could not be loaded. Please retry.', emptyHistory: 'No saved revisions yet.', viewRevision: 'View text',
      restoredFrom: 'Restored from revision {revision}', revisionDetails: 'Custom text in revision {revision}', revisionDefaults: 'Scenarios not listed use their default text.', allDefault: 'All scenarios use default text.',
      rollback: 'Roll back to this revision', rollbackConfirm: 'Apply all text from revision {revision} as a new revision? This replaces unsaved drafts on this page.', confirmRollback: 'Confirm and apply rollback'
    }
  }
}
