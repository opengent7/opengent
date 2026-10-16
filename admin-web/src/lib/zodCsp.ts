import { z } from "zod";

// Admin Web 使用不允许 unsafe-eval 的 CSP；在任何 schema 解析前关闭 Zod 的 JIT 探测。
z.config({ jitless: true });
