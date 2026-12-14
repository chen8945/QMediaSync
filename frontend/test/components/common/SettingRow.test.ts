// @vitest-environment happy-dom
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { mount } from '@vue/test-utils'
import { ElForm, ElFormItem, ElInput, ElRadioButton, ElRadioGroup } from 'element-plus'
import { defineComponent, reactive, ref } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import { extractMediaBlock } from '../../support/css'

describe('SettingSection', () => {
  it('渲染外置标题、描述与卡片内容区，并支持插槽', () => {
    const wrapper = mount(SettingSection, {
      props: {
        title: '过滤规则',
        description: '配置扩展名与排除条件',
      },
      slots: {
        actions: '<button type="button">重置</button>',
        default: '<div class="body-item">内容</div>',
      },
    })

    expect(wrapper.find('.qms-setting-group__title').text()).toBe('过滤规则')
    expect(wrapper.find('.qms-setting-group__desc').text()).toBe('配置扩展名与排除条件')
    expect(wrapper.find('.qms-setting-group__actions').text()).toContain('重置')
    expect(wrapper.find('.qms-card.qms-setting-group__card .body-item').text()).toBe('内容')
  })

  it('无标题和描述时不渲染空 header', () => {
    const wrapper = mount(SettingSection, {
      slots: {
        default: '<span>仅内容</span>',
      },
    })

    expect(wrapper.find('.qms-setting-group__header').exists()).toBe(false)
    expect(wrapper.find('.qms-card').text()).toContain('仅内容')
  })
})

describe('SettingRow', () => {
  it('非表单场景以原生 div 渲染行容器，支持 inline/stacked/danger 与 extra 插槽', () => {
    const wrapper = mount(SettingRow, {
      props: {
        label: '危险操作',
        labelId: 'danger-row-label',
        settingKey: 'danger-action',
        description: '删除后不可恢复',
        layout: 'stacked',
        danger: true,
      },
      slots: {
        default: '<button type="button">执行</button>',
        extra: '<p>补充说明</p>',
      },
    })

    expect(wrapper.findComponent(ElFormItem).exists()).toBe(false)
    expect(wrapper.classes()).toContain('qms-setting-row')
    expect(wrapper.classes()).toContain('qms-setting-row--stacked')
    expect(wrapper.classes()).toContain('qms-setting-row--danger')
    expect(wrapper.attributes('data-setting-label')).toBe('危险操作')
    expect(wrapper.attributes('data-setting-key')).toBe('danger-action')
    expect(wrapper.get('#danger-row-label').text()).toBe('危险操作')
    expect(wrapper.get('.qms-setting-row__desc').text()).toBe('删除后不可恢复')
    expect(wrapper.get('.qms-setting-row__control').text()).toContain('执行')
    expect(wrapper.get('.qms-setting-row__extra').text()).toContain('补充说明')
  })

  it('在 ElForm 内保留 .el-form-item__label 精确文案、aria-labelledby 关联与校验链路', async () => {
    const Host = defineComponent({
      components: { ElForm, ElInput, ElRadioButton, ElRadioGroup, SettingRow, SettingSection },
      setup() {
        const formRef = ref<InstanceType<typeof ElForm>>()
        const model = reactive({
          endpoint: '',
          preload: 0,
        })
        const rules = {
          endpoint: [{ required: true, message: '请输入服务地址', trigger: 'blur' }],
        }
        const customError = ref('')
        return { formRef, model, rules, customError }
      },
      template: `
        <el-form ref="formRef" :model="model" :rules="rules">
          <SettingSection title="基础设置">
            <SettingRow
              label="服务地址"
              description="仅支持 HTTP 或 HTTPS"
              prop="endpoint"
              :error="customError"
            >
              <el-input v-model="model.endpoint" />
              <template #extra>
                <p>用于媒体服务访问</p>
              </template>
            </SettingRow>
            <SettingRow
              label="启用预加载"
              description="提前获取播放链接"
              prop="preload"
            >
              <el-radio-group v-model="model.preload">
                <el-radio-button :value="1">启用</el-radio-button>
                <el-radio-button :value="0">关闭</el-radio-button>
              </el-radio-group>
            </SettingRow>
            <SettingRow label="无校验只读行">
              <span>只读值</span>
            </SettingRow>
          </SettingSection>
        </el-form>
      `,
    })

    const wrapper = mount(Host)
    await wrapper.vm.$nextTick()
    const items = wrapper.findAll('.el-form-item')
    expect(items).toHaveLength(3)

    // .el-form-item__label 保持精确标签文本，不混入 description
    const endpointItem = items.find(
      (item) => item.find('.el-form-item__label').text() === '服务地址',
    )
    expect(endpointItem).toBeDefined()
    expect(endpointItem!.attributes('data-setting-label')).toBe('服务地址')
    expect(endpointItem!.find('.qms-setting-row__desc').text()).toBe('仅支持 HTTP 或 HTTPS')
    expect(endpointItem!.find('.qms-setting-row__extra').text()).toBe('用于媒体服务访问')

    // aria-labelledby 与 label id 自动一致
    const preloadItem = items.find(
      (item) => item.find('.el-form-item__label').text() === '启用预加载',
    )!
    const group = preloadItem.get('[role="radiogroup"]')
    expect(group.attributes('aria-labelledby')).toBe(preloadItem.get('label').attributes('id'))

    // formRef.validate() 正常触发并展示字段校验错误（不因默认 required=false 被覆盖）
    const vm = wrapper.vm as unknown as {
      formRef?: { validate: () => Promise<boolean> }
      customError: string
    }
    await expect(vm.formRef!.validate()).rejects.toBeTruthy()
    await vi.waitFor(() => {
      expect(endpointItem!.find('.el-form-item__error').text()).toBe('请输入服务地址')
    })

    // 外部 error prop 正常驱动错误展示
    vm.customError = '表达式无效'
    await vi.waitFor(() => {
      expect(endpointItem!.find('.el-form-item__error').text()).toBe('表达式无效')
    })
  })

  it('桌面端统一两栏网格对齐并排除全宽区，同时保留平板列宽与移动端布局契约', () => {
    const tokensCss = readFileSync(resolve(__dirname, '../../../src/assets/tokens.css'), 'utf8')
    const desktopBlock = extractMediaBlock(tokensCss, '@media (min-width: 769px)')
    const tabletBlock = extractMediaBlock(
      tokensCss,
      '@media (max-width: 1024px) and (min-width: 769px)',
    )

    expect(desktopBlock).not.toContain('.qms-setting-group__card:has(')
    expect(desktopBlock).toContain('grid-template-columns: 168px minmax(0, 1fr);')
    expect(desktopBlock).toContain('padding-top: 6px;')
    expect(desktopBlock).toContain('min-height: var(--qms-control-height, 32px);')
    expect(desktopBlock).toContain(
      ':not(:has(.custom-css-editor, .theme-grid, .asset-list, .asset-editor))',
    )

    expect(tabletBlock).not.toContain('.qms-setting-group__card:has(')
    expect(tabletBlock).toContain('grid-template-columns: 148px minmax(0, 1fr);')

    expect(tokensCss).toContain(':has(.qms-setting-row__control > .el-switch:only-child)')
  })
})
