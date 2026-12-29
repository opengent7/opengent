-- +goose Up
-- 将 public 模式全部 RLS 策略及 app_pool_target_readable 中的作用域辅助函数调用包装为标量 InitPlan 子查询
-- (SELECT public.app_platform_scope()) / (SELECT public.app_tenant_id()) / (SELECT public.app_user_id())：
-- PostgreSQL 会内联 LANGUAGE sql STABLE 函数，并对 current_setting(...) = 'on' 套用 DEFAULT_EQ_SEL = 0.005
-- （平台作用域行数低估 200 倍），导致带 ORDER BY ... LIMIT 的清扫/灰度查询放弃早停索引扫描、全表排序并逐行求值 GUC。
-- 包装为标量 InitPlan 后，每个 GUC 每条语句仅求值一次并恢复正常基数估算；策略逻辑与隔离语义完全不变。

-- +goose StatementBegin
DO $$
DECLARE
    p record;
    wrapped_re constant text := '\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?(app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)(?:\s+AS\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?\s*\)';
    bare_re constant text := '(^|[^A-Za-z0-9_$."''])(?:(?:"public"|public)\s*\.\s*)?(app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)';
    nested_re constant text := '\(\s*SELECT\s+\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?(app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)';
    masked text;
    work_expr text;
    next_expr text;
    new_qual text;
    new_with_check text;
    qual_changed boolean;
    check_changed boolean;
    stmt text;
BEGIN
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

        IF p.qual IS NOT NULL THEN
            masked := regexp_replace(p.qual, wrapped_re, '__initplan_ok__', 'gi');
            IF masked ~* bare_re OR p.qual ~* nested_re THEN
                work_expr := p.qual;
                LOOP
                    next_expr := regexp_replace(work_expr, wrapped_re, ' public.\1() ', 'gi');
                    EXIT WHEN next_expr = work_expr;
                    work_expr := next_expr;
                END LOOP;
                new_qual := regexp_replace(work_expr, bare_re, '\1(SELECT public.\2())', 'gi');
                qual_changed := true;
            END IF;
        END IF;

        IF p.with_check IS NOT NULL THEN
            masked := regexp_replace(p.with_check, wrapped_re, '__initplan_ok__', 'gi');
            IF masked ~* bare_re OR p.with_check ~* nested_re THEN
                work_expr := p.with_check;
                LOOP
                    next_expr := regexp_replace(work_expr, wrapped_re, ' public.\1() ', 'gi');
                    EXIT WHEN next_expr = work_expr;
                    work_expr := next_expr;
                END LOOP;
                new_with_check := regexp_replace(work_expr, bare_re, '\1(SELECT public.\2())', 'gi');
                check_changed := true;
            END IF;
        END IF;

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
    p record;
    wrapped_re constant text := '\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?(app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)(?:\s+AS\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?\s*\)';
    work_expr text;
    next_expr text;
    new_qual text;
    new_with_check text;
    qual_changed boolean;
    check_changed boolean;
    stmt text;
BEGIN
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

        IF p.qual IS NOT NULL AND p.qual ~* wrapped_re THEN
            work_expr := p.qual;
            LOOP
                next_expr := regexp_replace(work_expr, wrapped_re, ' public.\1() ', 'gi');
                EXIT WHEN next_expr = work_expr;
                work_expr := next_expr;
            END LOOP;
            new_qual := work_expr;
            qual_changed := true;
        END IF;

        IF p.with_check IS NOT NULL AND p.with_check ~* wrapped_re THEN
            work_expr := p.with_check;
            LOOP
                next_expr := regexp_replace(work_expr, wrapped_re, ' public.\1() ', 'gi');
                EXIT WHEN next_expr = work_expr;
                work_expr := next_expr;
            END LOOP;
            new_with_check := work_expr;
            check_changed := true;
        END IF;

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
END
$$;
-- +goose StatementEnd
