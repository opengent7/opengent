-- +goose Up
-- 将 public 模式全部 RLS 策略及 app_pool_target_readable 中的作用域辅助函数调用包装为标量 InitPlan 子查询
-- (SELECT public.app_platform_scope()) / (SELECT public.app_tenant_id()) / (SELECT public.app_user_id())：
-- PostgreSQL 会内联 LANGUAGE sql STABLE 函数，并对 current_setting(...) = 'on' 套用 DEFAULT_EQ_SEL = 0.005
-- （平台作用域行数低估 200 倍），导致带 ORDER BY ... LIMIT 的清扫/灰度查询放弃早停索引扫描、全表排序并逐行求值 GUC。
-- 包装为标量 InitPlan 后，每个 GUC 每条语句仅求值一次并恢复正常基数估算；策略逻辑与隔离语义完全不变。

-- +goose StatementBegin
DO $$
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
    ch text;
    is_escape_str boolean;
    seg text;
    masked text;
    work_expr text;
    next_expr text;
    rebuilt text;
    slot_changed boolean;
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

            n := char_length(src);
            i := 1;
            seg_start := 1;
            rebuilt := '';
            slot_changed := false;

            -- 词法拆分 SQL 代码段与单引号字符串字面量（支持 '' 与 E'\'' / \\ 转义），并完整跳过双引号标识符，
            -- 保证正则重写仅作用于非字面量代码段，绝不篡改字面量内容。
            WHILE i <= n LOOP
                ch := substr(src, i, 1);

                IF ch = '"' THEN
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
                    CONTINUE;
                END IF;

                is_escape_str := (ch = 'E' OR ch = 'e')
                    AND i < n AND substr(src, i + 1, 1) = ''''
                    AND (i = 1 OR substr(src, i - 1, 1) !~ '[A-Za-z0-9_$]');

                IF is_escape_str OR ch = '''' THEN
                    IF i > seg_start THEN
                        seg := substr(src, seg_start, i - seg_start);
                        masked := regexp_replace(seg, wrapped_re, '__initplan_ok__', 'gi');
                        IF masked ~* bare_re OR seg ~* nested_re THEN
                            work_expr := seg;
                            LOOP
                                next_expr := regexp_replace(work_expr, wrapped_re, ' public.\1() ', 'gi');
                                EXIT WHEN next_expr = work_expr;
                                work_expr := next_expr;
                            END LOOP;
                            seg := regexp_replace(work_expr, bare_re, '\1(SELECT public.\2())', 'gi');
                            slot_changed := true;
                        END IF;
                        rebuilt := rebuilt || seg;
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

                    rebuilt := rebuilt || substr(src, lit_start, i - lit_start);
                    seg_start := i;
                    CONTINUE;
                END IF;

                i := i + 1;
            END LOOP;

            IF seg_start <= n THEN
                seg := substr(src, seg_start, n - seg_start + 1);
                masked := regexp_replace(seg, wrapped_re, '__initplan_ok__', 'gi');
                IF masked ~* bare_re OR seg ~* nested_re THEN
                    work_expr := seg;
                    LOOP
                        next_expr := regexp_replace(work_expr, wrapped_re, ' public.\1() ', 'gi');
                        EXIT WHEN next_expr = work_expr;
                        work_expr := next_expr;
                    END LOOP;
                    seg := regexp_replace(work_expr, bare_re, '\1(SELECT public.\2())', 'gi');
                    slot_changed := true;
                END IF;
                rebuilt := rebuilt || seg;
            END IF;

            IF slot_changed THEN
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
$$;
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
DO $$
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
    ch text;
    is_escape_str boolean;
    seg text;
    work_expr text;
    next_expr text;
    rebuilt text;
    slot_changed boolean;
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

            n := char_length(src);
            i := 1;
            seg_start := 1;
            rebuilt := '';
            slot_changed := false;

            WHILE i <= n LOOP
                ch := substr(src, i, 1);

                IF ch = '"' THEN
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
                    CONTINUE;
                END IF;

                is_escape_str := (ch = 'E' OR ch = 'e')
                    AND i < n AND substr(src, i + 1, 1) = ''''
                    AND (i = 1 OR substr(src, i - 1, 1) !~ '[A-Za-z0-9_$]');

                IF is_escape_str OR ch = '''' THEN
                    IF i > seg_start THEN
                        seg := substr(src, seg_start, i - seg_start);
                        IF seg ~* wrapped_re THEN
                            work_expr := seg;
                            LOOP
                                next_expr := regexp_replace(work_expr, wrapped_re, ' public.\1() ', 'gi');
                                EXIT WHEN next_expr = work_expr;
                                work_expr := next_expr;
                            END LOOP;
                            seg := work_expr;
                            slot_changed := true;
                        END IF;
                        rebuilt := rebuilt || seg;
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

                    rebuilt := rebuilt || substr(src, lit_start, i - lit_start);
                    seg_start := i;
                    CONTINUE;
                END IF;

                i := i + 1;
            END LOOP;

            IF seg_start <= n THEN
                seg := substr(src, seg_start, n - seg_start + 1);
                IF seg ~* wrapped_re THEN
                    work_expr := seg;
                    LOOP
                        next_expr := regexp_replace(work_expr, wrapped_re, ' public.\1() ', 'gi');
                        EXIT WHEN next_expr = work_expr;
                        work_expr := next_expr;
                    END LOOP;
                    seg := work_expr;
                    slot_changed := true;
                END IF;
                rebuilt := rebuilt || seg;
            END IF;

            IF slot_changed THEN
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
$$;
-- +goose StatementEnd
