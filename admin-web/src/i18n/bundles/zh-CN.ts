import auth from "../locales/zh-CN/auth.json";
import common from "../locales/zh-CN/common.json";
import nav from "../locales/zh-CN/nav.json";
import shell from "../locales/zh-CN/shell.json";
import status from "../locales/zh-CN/status.json";
import type { LocaleMessages } from "./namespaces";

/** 首屏必需的核心命名空间（其余功能命名空间由 `~/i18n` 后端按路由/组件按需懒加载）。 */
const coreMessages: LocaleMessages = { auth, common, nav, shell, status };

export default coreMessages;
