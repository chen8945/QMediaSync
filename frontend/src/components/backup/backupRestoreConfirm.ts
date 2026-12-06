import { h } from 'vue'
import { ElMessageBox } from 'element-plus'

export interface RestoreConfirmDetail {
  label: string
  value: string
}

export interface ConfirmDatabaseRestoreOptions {
  title: string
  details?: readonly RestoreConfirmDetail[]
  confirmButtonClass?: string
}

/**
 * 弹出统一的数据库恢复风险确认框，使用纯 VNode 渲染避免 HTML 字符串注入。
 */
export const confirmDatabaseRestore = ({
  title,
  details = [],
  confirmButtonClass,
}: ConfirmDatabaseRestoreOptions) => {
  const content = h('div', { style: 'line-height: 1.8;' }, [
    ...details.map((item) => h('p', [h('strong', `${item.label}：`), item.value])),
    h(
      'p',
      '此操作将替换当前业务数据，本实例的备份历史保留，导入失败会回滚；如果提交结果异常，请查看日志核验数据。',
    ),
    h('p', '迁移时请一并保留原 config/，尤其是 encryption.key。'),
    h(
      'p',
      {
        style:
          'color: var(--el-color-danger); font-weight: bold; font-size: 16px; margin-top: 8px;',
      },
      '恢复期间服务暂停；进入维护后，无论恢复成功或失败，都需重启应用服务后重新登录。支持的运行方式可在结果弹窗中点击“重启服务”。',
    ),
  ])

  return ElMessageBox.confirm(content, title, {
    confirmButtonText: '确认恢复',
    cancelButtonText: '取消',
    type: 'warning',
    ...(confirmButtonClass ? { confirmButtonClass } : {}),
  })
}
