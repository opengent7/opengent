import auth from "../locales/en-US/auth.json";
import common from "../locales/en-US/common.json";
import nav from "../locales/en-US/nav.json";
import shell from "../locales/en-US/shell.json";
import status from "../locales/en-US/status.json";
import type { LocaleMessages } from "./namespaces";

/** Core namespaces needed for first paint; feature namespaces lazy-load on demand via `~/i18n`. */
const coreMessages: LocaleMessages = { auth, common, nav, shell, status };

export default coreMessages;
