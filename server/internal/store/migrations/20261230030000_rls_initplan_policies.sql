-- +goose Up
-- 将 public 模式全部 RLS 策略及 app_pool_target_readable 中的作用域辅助函数调用包装为标量 InitPlan 子查询
-- (SELECT public.app_platform_scope()) / (SELECT public.app_tenant_id()) / (SELECT public.app_user_id())：
-- PostgreSQL 会内联 LANGUAGE sql STABLE 函数，并对 current_setting(...) = 'on' 套用 DEFAULT_EQ_SEL = 0.005
-- （平台作用域行数低估 200 倍），导致带 ORDER BY ... LIMIT 的清扫/灰度查询放弃早停索引扫描、全表排序并逐行求值 GUC。
-- 包装为标量 InitPlan 后，每个 GUC 每条语句仅求值一次并恢复正常基数估算；策略逻辑与隔离语义完全不变。

-- +goose StatementBegin
DO $rls_initplan$
DECLARE
    prev_search_path text := pg_catalog.current_setting('search_path');
    p record;
    wrapped_re constant text := '\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?(app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)(?:\s+AS\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?\s*\)';
    bare_re constant text := '(^|[^A-Za-z0-9_$."''])(?:(?:"public"|public)\s*\.\s*)?(app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)';
    nested_re constant text := '\(\s*SELECT\s+\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?(app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)';
    slot int;
    src text;
    n int;
    i int;
    seg_start int;
    lit_start int;
    lit_end int;
    lit text;
    ch text;
    is_escape_str boolean;
    dq_tag text;
    tag_len int;
    body_pos int;
    close_rel int;
    tok_prefix text;
    tok_count int;
    placeholders text[];
    tokens text[];
    ph text;
    skeleton text;
    masked text;
    work_expr text;
    next_expr text;
    rebuilt text;
    k int;
    new_qual text;
    new_with_check text;
    qual_changed boolean;
    check_changed boolean;
    stmt text;
BEGIN
    -- 在 public, pg_catalog 下读写 pg_policies 与执行 ALTER POLICY，确保引用了非限定
    -- app_pool_tenant() / app_pool_target_readable(...) 等对象的既有策略在调用方 search_path = '' 时也能安全重解析。
    PERFORM pg_catalog.set_config('search_path', 'public, pg_catalog', true);

    FOR p IN
        SELECT schemaname, tablename, policyname, qual, with_check
        FROM pg_catalog.pg_policies
        WHERE schemaname = 'public'
        ORDER BY tablename, policyname
    LOOP
        qual_changed := false;
        check_changed := false;
        new_qual := NULL;
        new_with_check := NULL;

        FOR slot IN 1..2 LOOP
            src := CASE WHEN slot = 1 THEN p.qual ELSE p.with_check END;
            IF src IS NULL THEN
                CONTINUE;
            END IF;

            tok_prefix := '__og_tok_';
            WHILE position(tok_prefix IN src) > 0 LOOP
                tok_prefix := tok_prefix || 'x_';
            END LOOP;

            n := char_length(src);
            i := 1;
            seg_start := 1;
            tok_count := 0;
            placeholders := ARRAY[]::text[];
            tokens := ARRAY[]::text[];
            skeleton := '';

            -- 将字符串字面量（'...' / E'...' / $$...$$ / $tag$...$tag$）与双引号标识符（"..."，保留精确 "public" 以便识别模式限定）
            -- 替换为无冲突占位符，仅对剩余 SQL 代码骨架执行正则重写，再按字节原样还原受保护词元。
            WHILE i <= n LOOP
                ch := substr(src, i, 1);

                IF ch = '"' THEN
                    IF i > seg_start THEN
                        skeleton := skeleton || substr(src, seg_start, i - seg_start);
                    END IF;
                    lit_start := i;
                    i := i + 1;
                    WHILE i <= n LOOP
                        IF substr(src, i, 1) = '"' THEN
                            IF i < n AND substr(src, i + 1, 1) = '"' THEN
                                i := i + 2;
                                CONTINUE;
                            END IF;
                            i := i + 1;
                            EXIT;
                        END IF;
                        i := i + 1;
                    END LOOP;
                    lit := substr(src, lit_start, i - lit_start);
                    IF lit = '"public"' THEN
                        skeleton := skeleton || lit;
                    ELSE
                        tok_count := tok_count + 1;
                        ph := tok_prefix || 'q' || tok_count || '__';
                        placeholders := array_append(placeholders, ph);
                        tokens := array_append(tokens, lit);
                        skeleton := skeleton || ph;
                    END IF;
                    seg_start := i;
                    CONTINUE;
                END IF;

                is_escape_str := (ch = 'E' OR ch = 'e')
                    AND i < n AND substr(src, i + 1, 1) = ''''
                    AND (i = 1 OR substr(src, i - 1, 1) !~ '[A-Za-z0-9_$]');

                IF is_escape_str OR ch = '''' THEN
                    IF i > seg_start THEN
                        skeleton := skeleton || substr(src, seg_start, i - seg_start);
                    END IF;
                    lit_start := i;
                    IF is_escape_str THEN
                        i := i + 2;
                    ELSE
                        i := i + 1;
                    END IF;
                    WHILE i <= n LOOP
                        ch := substr(src, i, 1);
                        IF is_escape_str AND ch = '\' AND i < n THEN
                            i := i + 2;
                            CONTINUE;
                        END IF;
                        IF ch = '''' THEN
                            IF i < n AND substr(src, i + 1, 1) = '''' THEN
                                i := i + 2;
                                CONTINUE;
                            END IF;
                            i := i + 1;
                            EXIT;
                        END IF;
                        i := i + 1;
                    END LOOP;
                    tok_count := tok_count + 1;
                    ph := tok_prefix || 's' || tok_count || '__';
                    placeholders := array_append(placeholders, ph);
                    tokens := array_append(tokens, substr(src, lit_start, i - lit_start));
                    skeleton := skeleton || ph;
                    seg_start := i;
                    CONTINUE;
                END IF;

                IF ch = '$' AND (i = 1 OR substr(src, i - 1, 1) !~ '[A-Za-z0-9_$]') THEN
                    dq_tag := substring(substr(src, i) FROM '^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$');
                    IF dq_tag IS NOT NULL THEN
                        IF i > seg_start THEN
                            skeleton := skeleton || substr(src, seg_start, i - seg_start);
                        END IF;
                        tag_len := char_length(dq_tag);
                        body_pos := i + tag_len;
                        close_rel := strpos(substr(src, body_pos), dq_tag);
                        IF close_rel > 0 THEN
                            lit_end := body_pos + close_rel - 1 + tag_len;
                        ELSE
                            lit_end := n + 1;
                        END IF;
                        tok_count := tok_count + 1;
                        ph := tok_prefix || 's' || tok_count || '__';
                        placeholders := array_append(placeholders, ph);
                        tokens := array_append(tokens, substr(src, i, lit_end - i));
                        skeleton := skeleton || ph;
                        i := lit_end;
                        seg_start := i;
                        CONTINUE;
                    END IF;
                END IF;

                i := i + 1;
            END LOOP;

            IF seg_start <= n THEN
                skeleton := skeleton || substr(src, seg_start, n - seg_start + 1);
            END IF;

            masked := regexp_replace(skeleton, wrapped_re, '__initplan_ok__', 'gi');
            IF masked ~* bare_re OR skeleton ~* nested_re THEN
                work_expr := skeleton;
                LOOP
                    next_expr := regexp_replace(work_expr, wrapped_re, ' public.\1() ', 'gi');
                    EXIT WHEN next_expr = work_expr;
                    work_expr := next_expr;
                END LOOP;
                rebuilt := regexp_replace(work_expr, bare_re, '\1(SELECT public.\2())', 'gi');
                FOR k IN 1..tok_count LOOP
                    rebuilt := replace(rebuilt, placeholders[k], tokens[k]);
                END LOOP;
                IF slot = 1 THEN
                    new_qual := rebuilt;
                    qual_changed := true;
                ELSE
                    new_with_check := rebuilt;
                    check_changed := true;
                END IF;
            END IF;
        END LOOP;

        IF qual_changed OR check_changed THEN
            stmt := format('ALTER POLICY %I ON %I.%I', p.policyname, p.schemaname, p.tablename);
            IF qual_changed THEN
                stmt := stmt || ' USING (' || new_qual || ')';
            END IF;
            IF check_changed THEN
                stmt := stmt || ' WITH CHECK (' || new_with_check || ')';
            END IF;
            EXECUTE stmt;
        END IF;
    END LOOP;

    PERFORM pg_catalog.set_config('search_path', prev_search_path, true);
END
$rls_initplan$;
-- +goose StatementEnd

CREATE OR REPLACE FUNCTION public.app_pool_target_readable(target text) RETURNS boolean LANGUAGE sql STABLE
    AS $$
        SELECT EXISTS (SELECT 1 FROM public.target_pool_grants g WHERE g.target_id = target)
            OR EXISTS (SELECT 1 FROM public.agent_instances i
                       WHERE i.tenant_id = (SELECT public.app_tenant_id()) AND i.target_id = target AND i.state <> 'purged')
    $$;

-- +goose Down
CREATE OR REPLACE FUNCTION public.app_pool_target_readable(target text) RETURNS boolean LANGUAGE sql STABLE
    AS $$
        SELECT EXISTS (SELECT 1 FROM public.target_pool_grants g WHERE g.target_id = target)
            OR EXISTS (SELECT 1 FROM public.agent_instances i
                       WHERE i.tenant_id = public.app_tenant_id() AND i.target_id = target AND i.state <> 'purged')
    $$;

-- +goose StatementBegin
DO $rls_initplan$
DECLARE
    prev_search_path text := pg_catalog.current_setting('search_path');
    p record;
    wrapped_re constant text := '\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?(app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)(?:\s+AS\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?\s*\)';
    slot int;
    src text;
    n int;
    i int;
    seg_start int;
    lit_start int;
    lit_end int;
    lit text;
    ch text;
    is_escape_str boolean;
    dq_tag text;
    tag_len int;
    body_pos int;
    close_rel int;
    tok_prefix text;
    tok_count int;
    placeholders text[];
    tokens text[];
    ph text;
    skeleton text;
    work_expr text;
    next_expr text;
    rebuilt text;
    k int;
    new_qual text;
    new_with_check text;
    qual_changed boolean;
    check_changed boolean;
    stmt text;
BEGIN
    PERFORM pg_catalog.set_config('search_path', 'public, pg_catalog', true);

    FOR p IN
        SELECT schemaname, tablename, policyname, qual, with_check
        FROM pg_catalog.pg_policies
        WHERE schemaname = 'public'
        ORDER BY tablename, policyname
    LOOP
        qual_changed := false;
        check_changed := false;
        new_qual := NULL;
        new_with_check := NULL;

        FOR slot IN 1..2 LOOP
            src := CASE WHEN slot = 1 THEN p.qual ELSE p.with_check END;
            IF src IS NULL THEN
                CONTINUE;
            END IF;

            tok_prefix := '__og_tok_';
            WHILE position(tok_prefix IN src) > 0 LOOP
                tok_prefix := tok_prefix || 'x_';
            END LOOP;

            n := char_length(src);
            i := 1;
            seg_start := 1;
            tok_count := 0;
            placeholders := ARRAY[]::text[];
            tokens := ARRAY[]::text[];
            skeleton := '';

            WHILE i <= n LOOP
                ch := substr(src, i, 1);

                IF ch = '"' THEN
                    IF i > seg_start THEN
                        skeleton := skeleton || substr(src, seg_start, i - seg_start);
                    END IF;
                    lit_start := i;
                    i := i + 1;
                    WHILE i <= n LOOP
                        IF substr(src, i, 1) = '"' THEN
                            IF i < n AND substr(src, i + 1, 1) = '"' THEN
                                i := i + 2;
                                CONTINUE;
                            END IF;
                            i := i + 1;
                            EXIT;
                        END IF;
                        i := i + 1;
                    END LOOP;
                    lit := substr(src, lit_start, i - lit_start);
                    IF lit = '"public"' THEN
                        skeleton := skeleton || lit;
                    ELSE
                        tok_count := tok_count + 1;
                        ph := tok_prefix || 'q' || tok_count || '__';
                        placeholders := array_append(placeholders, ph);
                        tokens := array_append(tokens, lit);
                        skeleton := skeleton || ph;
                    END IF;
                    seg_start := i;
                    CONTINUE;
                END IF;

                is_escape_str := (ch = 'E' OR ch = 'e')
                    AND i < n AND substr(src, i + 1, 1) = ''''
                    AND (i = 1 OR substr(src, i - 1, 1) !~ '[A-Za-z0-9_$]');

                IF is_escape_str OR ch = '''' THEN
                    IF i > seg_start THEN
                        skeleton := skeleton || substr(src, seg_start, i - seg_start);
                    END IF;
                    lit_start := i;
                    IF is_escape_str THEN
                        i := i + 2;
                    ELSE
                        i := i + 1;
                    END IF;
                    WHILE i <= n LOOP
                        ch := substr(src, i, 1);
                        IF is_escape_str AND ch = '\' AND i < n THEN
                            i := i + 2;
                            CONTINUE;
                        END IF;
                        IF ch = '''' THEN
                            IF i < n AND substr(src, i + 1, 1) = '''' THEN
                                i := i + 2;
                                CONTINUE;
                            END IF;
                            i := i + 1;
                            EXIT;
                        END IF;
                        i := i + 1;
                    END LOOP;
                    tok_count := tok_count + 1;
                    ph := tok_prefix || 's' || tok_count || '__';
                    placeholders := array_append(placeholders, ph);
                    tokens := array_append(tokens, substr(src, lit_start, i - lit_start));
                    skeleton := skeleton || ph;
                    seg_start := i;
                    CONTINUE;
                END IF;

                IF ch = '$' AND (i = 1 OR substr(src, i - 1, 1) !~ '[A-Za-z0-9_$]') THEN
                    dq_tag := substring(substr(src, i) FROM '^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$');
                    IF dq_tag IS NOT NULL THEN
                        IF i > seg_start THEN
                            skeleton := skeleton || substr(src, seg_start, i - seg_start);
                        END IF;
                        tag_len := char_length(dq_tag);
                        body_pos := i + tag_len;
                        close_rel := strpos(substr(src, body_pos), dq_tag);
                        IF close_rel > 0 THEN
                            lit_end := body_pos + close_rel - 1 + tag_len;
                        ELSE
                            lit_end := n + 1;
                        END IF;
                        tok_count := tok_count + 1;
                        ph := tok_prefix || 's' || tok_count || '__';
                        placeholders := array_append(placeholders, ph);
                        tokens := array_append(tokens, substr(src, i, lit_end - i));
                        skeleton := skeleton || ph;
                        i := lit_end;
                        seg_start := i;
                        CONTINUE;
                    END IF;
                END IF;

                i := i + 1;
            END LOOP;

            IF seg_start <= n THEN
                skeleton := skeleton || substr(src, seg_start, n - seg_start + 1);
            END IF;

            IF skeleton ~* wrapped_re THEN
                work_expr := skeleton;
                LOOP
                    next_expr := regexp_replace(work_expr, wrapped_re, ' public.\1() ', 'gi');
                    EXIT WHEN next_expr = work_expr;
                    work_expr := next_expr;
                END LOOP;
                rebuilt := work_expr;
                FOR k IN 1..tok_count LOOP
                    rebuilt := replace(rebuilt, placeholders[k], tokens[k]);
                END LOOP;
                IF slot = 1 THEN
                    new_qual := rebuilt;
                    qual_changed := true;
                ELSE
                    new_with_check := rebuilt;
                    check_changed := true;
                END IF;
            END IF;
        END LOOP;

        IF qual_changed OR check_changed THEN
            stmt := format('ALTER POLICY %I ON %I.%I', p.policyname, p.schemaname, p.tablename);
            IF qual_changed THEN
                stmt := stmt || ' USING (' || new_qual || ')';
            END IF;
            IF check_changed THEN
                stmt := stmt || ' WITH CHECK (' || new_with_check || ')';
            END IF;
            EXECUTE stmt;
        END IF;
    END LOOP;

    PERFORM pg_catalog.set_config('search_path', prev_search_path, true);
END
$rls_initplan$;
-- +goose StatementEnd
