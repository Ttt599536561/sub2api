export default {
  qqReplyTemplates: {
    title: 'QQ 机器人',
    sessionChanged: '登录会话或账号权限已变化，私有信息已清空。请重新打开此页继续。',
    actor: '操作人 ID',
    templates: {
      title: '回复文案', hint: '选择回复场景，修改文字并查看效果，满意后点击保存。未保存的修改只保留在当前页面。',
      syncHint: '统一菜单和智商回复通常在 60 秒内同步；同步失败时保留最近有效文案或使用默认文案。',
      reload: '重新读取文案', reloadConfirm: '重新读取将丢弃本页未保存的草稿并载入最新版本。', confirmReload: '丢弃草稿并重新读取',
      loadFailed: '无法读取回复文案，请重试。未载入配置前无法编辑或保存。', conflict: '文案已被其他管理员更新，本页草稿已保留。请先复制需要保留的文字，再重新读取最新版本；不会自动覆盖或重试。',
      saveFailed: '保存未完成，请检查提示并重试。重新读取可核对当前版本。', saved: '回复文案已保存并生效。', rolledBack: '已将所选历史文案保存为一个新版本。',
      category: '消息分类', allCategories: '全部分类', template: '回复场景', text: '文案内容', unsaved: '有未保存的草稿', currentRevision: '版本 {revision}',
      categories: { common: '通用菜单', iq: '智商查询' },
      length: '文案长度 {length} / {max}', lengthSimple: '文案长度 {length} / {max}', lengthHint: '机器人回复最多 2000 字，部分表情会占用更多长度。',
      variables: '自动填写内容', variableHint: '双括号中的内容会由机器人自动填写，不需要输入具体值。点击下方项目可添加到文案中。',
      autoContentTitle: '自动填写内容', autoContentHint: '自动内容均为可选，可全部删除，或直接写自己的文字。点击下方项目可插入，也可重复添加。',
      editorHint: '整段回复由你决定：可以改文字、加说明，或删掉不想展示的时间、分组等信息。双括号内容会自动填写，删除时连同双括号一起删除。',
      optionalContent: '可选', variableLimit: '最多 {limit} 字', noVariables: '此回复只需填写普通文字。', tooLong: '机器人回复可能超过 2000 字，请缩短文案后保存。',
      preview: '查看回复效果', fakePreview: '机器人回复效果', previewHint: '这里使用示例数据，不发送群消息。', previewLength: '预览长度 {length} / {max}', previewLengthSimple: '{length} / {max} 字', previewFailed: '暂时无法预览，请点击重试。',
      livePreviewTitle: '机器人回复效果', livePreviewHint: '修改后自动预览。只展示你写下或插入的内容；分组和截图时间等使用示例数据，实际回复会填入当时的真实内容。',
      previewPending: '正在生成预览…', previewUpdating: '正在更新预览…', previewRetry: '重试预览', previewRefresh: '刷新预览', previewEmpty: '填写文案后，这里会显示机器人回复的效果。', previewInvalid: '请先修正文案，再查看效果。', previewBotName: '机器人',
      unknownVariableDescription: '机器人会自动填写此内容，不需要时可以删除整段双括号内容。',
      variableInfo: {
        iq_commands: { label: '智商查询指令', description: '显示查询模型状态的指令和使用示例。' },
        group_names: { label: '可用分组名称', description: '列出当前可以查询的分组。' },
        usage_rules: { label: '使用说明', description: '说明如何在群内提及机器人并查询检测结果。' },
        group_title: { label: '本次查询分组', description: '填入用户这次查询的分组名称。' },
        captured_at: { label: '截图时间', description: '填入这张截图的实际生成时间。' },
        timezone: { label: '时间所属时区', description: '说明截图时间使用的时区。' },
        schedule_rules: { label: '自动检测安排', description: '说明自动检测的时间间隔和暂停时段。' },
        query_rules: { label: '查询说明', description: '说明本次查询使用已有结果，不会额外发起模型检测。' },
        delivery_rules: { label: '截图送达说明', description: '说明当前是否能够确认截图或查询结果已经送达。' },
      },
      validation: { unknownTemplate: '此回复场景不可用，请重新读取文案。', emptyTemplate: '请先填写回复文字。', emptyRenderedText: '这段内容没有产生可发送的文字，请加一句文字或选择其他内容。', invalidCharacter: '文案中有无法识别的特殊字符，请删除后重试。', unknownVariable: '含有此场景无法自动填写的内容，请使用下方“自动填写内容”添加。', malformedVariable: '自动填写内容的双括号不完整，请从下方重新添加。', tooLong: '机器人回复可能超过 2000 字，请缩短普通文字。', invalidTemplate: '请按提示检查文案中的自动填写内容后重试。' },
      restoreSelected: '本项恢复默认', restoreAll: '全部恢复默认', save: '保存并生效',
      history: '版本历史', historyHint: '最多显示最近 50 个版本。查看历史不会改动草稿；回滚需再次确认，并生成新版本。', historyFailed: '无法读取历史版本，请重试。', emptyHistory: '暂无已保存的历史版本。', viewRevision: '查看文案',
      restoredFrom: '从版本 {revision} 恢复', revisionDetails: '版本 {revision} 的自定义文案', revisionDefaults: '未列出的场景使用默认文案。', allDefault: '全部场景使用默认文案。',
      rollback: '回滚到此版本', rollbackConfirm: '确认将版本 {revision} 的全部文案应用为新版本？此操作会替换本页未保存的草稿。', confirmRollback: '确认回滚并生效'
    }
  }
}
