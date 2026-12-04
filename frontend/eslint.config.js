import pluginVue from 'eslint-plugin-vue'
import vueTsEslintConfig from '@vue/eslint-config-typescript'
import skipFormatting from '@vue/eslint-config-prettier/skip-formatting'

const restrictDeviceListenerPattern = {
  regex: '^(?:@/utils/|(?:\\.\\./)+(?:utils/)?|\\./)deviceUtils(?:\\.[cm]?[jt]s)?$',
  importNames: ['onDeviceTypeChange'],
  message: '请使用 @/composables/useDeviceType，禁止在组件/业务模块直接导入 onDeviceTypeChange。',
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
    name: 'app/arch-api-boundaries',
    files: ['src/api/**/*.{ts,vue}'],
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
    },
  },
  {
    name: 'app/arch-common-boundaries',
    files: ['src/components/common/**/*.{ts,vue}'],
    rules: {
      'no-restricted-imports': [
        'error',
        {
          patterns: [
            restrictDeviceListenerPattern,
            {
              regex: '^(?:@/|(?:\\.\\./)+)(?:api|http|stores)(?:/|$)',
              message: 'src/components/common 共享原语禁止依赖 api、http 或 stores。',
            },
          ],
        },
      ],
    },
  },
  {
    name: 'app/arch-no-window-custom-event-bus',
    files: ['src/**/*.{ts,vue}'],
    rules: {
      'no-restricted-syntax': [
        'error',
        {
          selector:
            'NewExpression[callee.name="CustomEvent"], NewExpression[callee.property.name="CustomEvent"], NewExpression[callee.property.value="CustomEvent"]',
          message:
            '禁止使用 CustomEvent / window.CustomEvent 构造字符串事件总线（含变量中转），请使用类型化事件模块或 composable。',
        },
      ],
    },
  },
  skipFormatting,
]
