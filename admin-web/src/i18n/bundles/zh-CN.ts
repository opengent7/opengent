import { toNamespaces } from "./namespaces";

// 一种语言的全部命名空间合成一个分包，由 `~/i18n` 按需加载。`import.meta.glob` 的参数必须是字面量，所以每种语言一个文件。
export default toNamespaces(
  import.meta.glob<Record<string, unknown>>("../locales/zh-CN/*.json", {
    eager: true,
    import: "default",
  }),
);
