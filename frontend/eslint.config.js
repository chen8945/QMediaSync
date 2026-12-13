import pluginVue from 'eslint-plugin-vue'
import vueTsEslintConfig from '@vue/eslint-config-typescript'
import skipFormatting from '@vue/eslint-config-prettier/skip-formatting'

const restrictDeviceListenerPattern = {
  regex: String.raw`^(?:@/utils/|(?:\.{1,2}/)+(?:.*[/])?)deviceUtils(?:\.[cm]?[jt]s)?$`,
  importNames: ['onDeviceTypeChange'],
  message: '请使用 @/composables/useDeviceType，禁止在组件/业务模块直接导入 onDeviceTypeChange。',
}

const restrictCustomEventSyntax = {
  selector:
    'NewExpression[callee.name="CustomEvent"], NewExpression[callee.property.name="CustomEvent"], NewExpression[callee.property.value="CustomEvent"]',
  message:
    '禁止使用 CustomEvent / window.CustomEvent 构造字符串事件总线（含变量中转），请使用类型化事件模块或 composable。',
}

const restrictDynamicAxiosSyntax = {
  selector:
    'ImportExpression[source.value="axios"], ImportExpression[source.type="TemplateLiteral"][source.expressions.length=0][source.quasis.0.value.cooked="axios"]',
  message:
    '请通过 @/http/client 提供的共享实例或 @/http/errors 提供的错误工具访问 Axios，禁止动态导入 axios。',
}

const deviceUtilsDynamicRegex = String.raw`/^(?:@\/utils\/|(?:\.{1,2}\/)+(?:.*\/)?)deviceUtils(?:\.[cm]?[jt]s)?$/`
const restrictDynamicDeviceListenerSyntax = {
  selector: `ImportExpression[source.value=${deviceUtilsDynamicRegex}], ImportExpression[source.type="TemplateLiteral"][source.expressions.length=0][source.quasis.0.value.cooked=${deviceUtilsDynamicRegex}]`,
  message: '请使用 @/composables/useDeviceType，禁止动态导入 deviceUtils。',
}

const apiBoundaryDynamicRegex = String.raw`/^(?:@\/|(?:\.\.\/)+)(?:components|views|stores)(?:\/|$)/`
const apiComposablesDynamicRegex = String.raw`/^(?:@\/|(?:\.\.\/)+)composables(?:\/(?!useDirectoryOperationsBus(?:\.ts)?$)|$)/`
const restrictDynamicApiBoundariesSyntax = [
  {
    selector: `ImportExpression[source.value=${apiBoundaryDynamicRegex}], ImportExpression[source.type="TemplateLiteral"][source.expressions.length=0][source.quasis.0.value.cooked=${apiBoundaryDynamicRegex}]`,
    message: 'src/api 模块禁止动态反向依赖 components、views 或 stores。',
  },
  {
    selector: `ImportExpression[source.value=${apiComposablesDynamicRegex}], ImportExpression[source.type="TemplateLiteral"][source.expressions.length=0][source.quasis.0.value.cooked=${apiComposablesDynamicRegex}]`,
    message:
      'src/api 模块禁止动态反向依赖 composables（仅允许跨模块总线 @/composables/useDirectoryOperationsBus）。',
  },
]

const commonBoundaryDynamicRegex = String.raw`/^(?:@\/|(?:\.\.\/)+)(?:api|http|stores|views)(?:\/|$)/`
const restrictDynamicCommonBoundariesSyntax = {
  selector: `ImportExpression[source.value=${commonBoundaryDynamicRegex}], ImportExpression[source.type="TemplateLiteral"][source.expressions.length=0][source.quasis.0.value.cooked=${commonBoundaryDynamicRegex}]`,
  message: 'src/components/common 共享原语禁止动态依赖 api、http、stores 或 views。',
}

const hasRightIconClassInExpression = (node) => {
  if (!node) return false
  if (node.type === 'Literal' && typeof node.value === 'string') {
    return node.value.split(/\s+/).includes('el-icon--right')
  }
  if (node.type === 'TemplateLiteral') {
    const joined = node.quasis.map((quasi) => quasi.value.cooked ?? '').join('__EXPR__')
    return joined.split(/\s+/).includes('el-icon--right')
  }
  if (node.type === 'ArrayExpression') {
    return node.elements.some((element) => hasRightIconClassInExpression(element))
  }
  if (node.type === 'ObjectExpression') {
    return node.properties.some((prop) => {
      if (prop.type !== 'Property') return false
      const keyName =
        prop.key.type === 'Literal'
          ? String(prop.key.value)
          : prop.key.type === 'Identifier' && !prop.computed
            ? prop.key.name
            : ''
      if (!keyName.split(/\s+/).includes('el-icon--right')) return false
      return prop.value.type === 'Literal' && prop.value.value === true
    })
  }
  return false
}

const isElementTag = (node, normalizedName) =>
  node?.type === 'VElement' &&
  typeof node.rawName === 'string' &&
  node.rawName.toLowerCase().replace(/-/g, '') === normalizedName

const hasRightIconClass = (element) =>
  element.startTag.attributes.some((attr) => {
    if (!attr.directive) {
      return (
        attr.key.name === 'class' &&
        attr.value?.type === 'VLiteral' &&
        attr.value.value.split(/\s+/).includes('el-icon--right')
      )
    }
    return (
      attr.key.name?.name === 'bind' &&
      attr.key.argument?.type === 'VIdentifier' &&
      attr.key.argument.name === 'class' &&
      attr.value?.type === 'VExpressionContainer' &&
      hasRightIconClassInExpression(attr.value.expression)
    )
  })

const isInsideElButton = (node) => {
  let parent = node.parent
  while (parent && parent.type === 'VElement') {
    if (isElementTag(parent, 'elbutton')) return true
    parent = parent.parent
  }
  return false
}

const qmsPlugin = {
  rules: {
    'no-el-button-child-icon': {
      meta: {
        type: 'problem',
        docs: {
          description: 'el-button 动作图标统一使用 :icon，禁止手写非右置 el-icon 子节点',
        },
        schema: [],
        messages: {
          useIconProp:
            'el-button 动作图标请使用 Element Plus :icon 属性，禁止手写非右置（el-icon--right）的 <el-icon> 子节点。',
        },
      },
      create(context) {
        const parserServices = context.sourceCode?.parserServices
        if (!parserServices || typeof parserServices.defineTemplateBodyVisitor !== 'function') {
          return {}
        }

        return parserServices.defineTemplateBodyVisitor({
          VElement(node) {
            if (!isElementTag(node, 'elicon')) return
            if (!isInsideElButton(node)) return
            if (hasRightIconClass(node)) return

            context.report({
              node,
              messageId: 'useIconProp',
            })
          },
        })
      },
    },
  },
}

export default [
  {
    name: 'app/files-to-lint',
    files: ['**/*.{mjs,ts,mts,tsx,vue}'],
  },

  {
    name: 'app/files-to-ignore',
    ignores: ['**/dist/**', '**/dist-ssr/**', '**/coverage/**'],
  },

  ...pluginVue.configs['flat/essential'],
  ...vueTsEslintConfig(),
  {
    name: 'app/project-rules',
    files: ['**/*.{mjs,ts,mts,tsx,vue}'],
    rules: {
      'no-alert': 'warn',
      'no-console': ['warn', { allow: ['warn', 'error'] }],
      'no-debugger': 'error',
      'no-duplicate-imports': 'error',
      eqeqeq: ['error', 'smart'],

      '@typescript-eslint/consistent-type-imports': [
        'error',
        { prefer: 'type-imports', fixStyle: 'inline-type-imports' },
      ],
      '@typescript-eslint/no-import-type-side-effects': 'error',

      'vue/html-button-has-type': 'warn',
      'vue/no-ref-object-reactivity-loss': 'error',
      'vue/no-setup-props-reactivity-loss': 'error',
      'vue/no-template-shadow': 'warn',
      'vue/no-template-target-blank': 'error',
      'vue/no-unused-refs': 'warn',
      'vue/no-useless-v-bind': 'warn',
      'vue/no-v-html': 'warn',
      'vue/prefer-use-template-ref': 'warn',
      'vue/require-typed-ref': 'warn',
    },
  },
  // 注意：Flat Config 同名规则后者覆盖前者，下列 no-restricted-syntax 块按作用域叠加组合，避免互相覆盖。
  {
    name: 'app/arch-no-window-custom-event-bus',
    files: ['src/**/*.{ts,vue}'],
    rules: {
      'no-restricted-syntax': ['error', restrictCustomEventSyntax],
    },
  },
  {
    name: 'app/arch-no-direct-axios',
    files: ['src/**/*.{ts,vue}'],
    ignores: ['src/http/client.ts', 'src/http/errors.ts', 'src/**/*.d.ts'],
    rules: {
      '@typescript-eslint/no-restricted-imports': [
        'error',
        {
          paths: [
            {
              name: 'axios',
              message:
                '请通过 @/http/client 提供的共享实例或 @/http/errors 提供的错误工具访问 Axios，禁止直接值导入 axios（允许 import type）。',
              allowTypeImports: true,
            },
          ],
        },
      ],
      'no-restricted-syntax': ['error', restrictCustomEventSyntax, restrictDynamicAxiosSyntax],
    },
  },
  {
    name: 'app/arch-no-direct-device-listener',
    files: ['src/**/*.{ts,vue}'],
    ignores: ['src/composables/useDeviceType.ts'],
    rules: {
      'no-restricted-imports': [
        'error',
        {
          patterns: [restrictDeviceListenerPattern],
        },
      ],
    },
  },
  {
    name: 'app/arch-no-dynamic-device-listener',
    files: ['src/**/*.{ts,vue}'],
    ignores: [
      'src/composables/useDeviceType.ts',
      'src/http/client.ts',
      'src/http/errors.ts',
      'src/**/*.d.ts',
    ],
    rules: {
      'no-restricted-syntax': [
        'error',
        restrictCustomEventSyntax,
        restrictDynamicAxiosSyntax,
        restrictDynamicDeviceListenerSyntax,
      ],
    },
  },
  {
    name: 'app/arch-http-no-dynamic-device-listener',
    files: ['src/http/client.ts', 'src/http/errors.ts'],
    rules: {
      'no-restricted-syntax': [
        'error',
        restrictCustomEventSyntax,
        restrictDynamicDeviceListenerSyntax,
      ],
    },
  },
  {
    name: 'app/arch-api-boundaries',
    files: ['src/api/**/*.{ts,vue}'],
    ignores: ['src/**/*.d.ts'],
    rules: {
      'no-restricted-imports': [
        'error',
        {
          patterns: [
            restrictDeviceListenerPattern,
            {
              regex: '^(?:@/|(?:\\.\\./)+)(?:components|views|stores)(?:/|$)',
              message: 'src/api 模块禁止反向依赖 components、views 或 stores。',
            },
            {
              // 仅允许依赖零 DOM/Vue 的跨模块类型化事件总线 useDirectoryOperationsBus。
              regex:
                '^(?:@/|(?:\\.\\./)+)composables(?:/(?!useDirectoryOperationsBus(?:\\.ts)?$)|$)',
              message:
                'src/api 模块禁止反向依赖 composables（仅允许跨模块总线 @/composables/useDirectoryOperationsBus）。',
            },
          ],
        },
      ],
      'no-restricted-syntax': [
        'error',
        restrictCustomEventSyntax,
        restrictDynamicAxiosSyntax,
        restrictDynamicDeviceListenerSyntax,
        ...restrictDynamicApiBoundariesSyntax,
      ],
    },
  },
  {
    name: 'app/arch-common-boundaries',
    files: ['src/components/common/**/*.{ts,vue}'],
    ignores: ['src/**/*.d.ts'],
    rules: {
      'no-restricted-imports': [
        'error',
        {
          patterns: [
            restrictDeviceListenerPattern,
            {
              regex: '^(?:@/|(?:\\.\\./)+)(?:api|http|stores|views)(?:/|$)',
              message: 'src/components/common 共享原语禁止依赖 api、http、stores 或 views。',
            },
          ],
        },
      ],
      'no-restricted-syntax': [
        'error',
        restrictCustomEventSyntax,
        restrictDynamicAxiosSyntax,
        restrictDynamicDeviceListenerSyntax,
        restrictDynamicCommonBoundariesSyntax,
      ],
    },
  },
  {
    name: 'app/arch-el-button-action-icons',
    files: ['src/**/*.vue'],
    ignores: ['src/components/common/ResponsiveIconButton.vue'],
    plugins: {
      qms: qmsPlugin,
    },
    rules: {
      'qms/no-el-button-child-icon': 'error',
    },
  },
  skipFormatting,
]
