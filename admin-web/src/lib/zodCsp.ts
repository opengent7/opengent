import { z } from "zod";

// external: Zod 4 JIT compilation probes Function(), which violates strict CSP without unsafe-eval.
z.config({ jitless: true });
