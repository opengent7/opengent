package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// 省略返回 nil（不修改），显式 null 返回指向空串的指针（清除）。
func nullableID(raw json.RawMessage, field string) (*string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, nil
	}
	out := ""
	if string(raw) == "null" {
		return &out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil || out == "" {
		if err == nil {
			err = errors.New("must be a non-empty string or null")
		}
		return nil, errs.Wrap(errs.CodeInvalidArgument, field+" must be a string or null", err).WithDetails(map[string]any{"field": field})
	}
	return &out, nil
}

func (a *API) ListProjectImages(ctx context.Context, req gen.ListProjectImagesRequestObject) (gen.ListProjectImagesResponseObject, error) {
	v, err := a.CustomImages.ListProjectImages(ctx, req.Project)
	if err != nil {
		return nil, err
	}
	out := gen.ProjectImageList{
		Items: make([]gen.ProjectImage, 0, len(v.Items)), MemberImageChoice: v.MemberImageChoice, CanChoose: v.CanChoose,
		StandardImageChoice: v.StandardImageChoice, CanChooseStandard: v.CanChooseStandard,
		ProjectDefaultCustomImageId: optString(v.ProjectDefault), TenantDefaultCustomImageId: optString(v.TenantDefault),
	}
	out.EffectiveDefault.CustomImageId = optString(v.EffectiveDefault)
	out.EffectiveDefault.Source = gen.ProjectImageListEffectiveDefaultSource(v.EffectiveSource)
	for _, img := range v.Items {
		scope := gen.ProjectImageScopeTenant
		if img.ProjectID != "" {
			scope = gen.ProjectImageScopeProject
		}
		out.Items = append(out.Items, gen.ProjectImage{
			Id: img.ID, Key: img.Key, Name: img.Name, Description: img.Description, Scope: scope,
			PublishedRevision: int(img.PublishedRevision),
		})
	}
	return gen.ListProjectImages200JSONResponse(out), nil
}
