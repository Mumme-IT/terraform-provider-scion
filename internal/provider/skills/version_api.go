package skills

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"unicode"
)

type manifestFile struct {
	Path string `json:"path" tfsdk:"path"`
	Size int64  `json:"size" tfsdk:"size"`
	Hash string `json:"hash" tfsdk:"hash"`
	Mode string `json:"mode" tfsdk:"mode"`
}

func validFilePath(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.HasPrefix(name, "../") &&
		!strings.HasPrefix(name, "/") && path.Clean(name) == name &&
		!strings.ContainsAny(name, "\\") && !strings.ContainsFunc(name, unicode.IsControl)
}

func validateManifest(files []manifestFile) error {
	seen := make(map[string]bool, len(files))
	for i := range files {
		file := &files[i]
		if !validFilePath(file.Path) || file.Size < 0 || seen[file.Path] {
			return errors.New("invalid or duplicate manifest file")
		}
		seen[file.Path] = true
		if file.Mode == "" {
			file.Mode = "0644"
		}
	}
	for _, file := range files {
		for parent := path.Dir(file.Path); parent != "."; parent = path.Dir(parent) {
			if seen[parent] {
				return errors.New("a manifest file is also a parent directory")
			}
		}
	}
	slices.SortFunc(files, func(a, b manifestFile) int { return strings.Compare(a.Path, b.Path) })
	return nil
}

func contentHashes(files []manifestFile) (string, string) {
	v1, v2 := sha256.New(), sha256.New()
	for _, file := range files {
		fmt.Fprint(v1, file.Hash)
		fmt.Fprintf(v2, "%s\x00%s\x00%s\n", file.Path, file.Mode, file.Hash)
	}
	return fmt.Sprintf("sha256:%x", v1.Sum(nil)), fmt.Sprintf("sha256:%x", v2.Sum(nil))
}

type version struct {
	ID          string         `json:"id"`
	SkillID     string         `json:"skillId"`
	Number      string         `json:"version"`
	Status      string         `json:"status"`
	PublisherID string         `json:"publisherId"`
	Hash        string         `json:"contentHash"`
	HashV2      string         `json:"contentHashV2"`
	Files       []manifestFile `json:"files"`
}

func (v version) validate(skillID string) error {
	if v.SkillID != skillID || !uuid.MatchString(v.ID) || v.Number == "" {
		return errors.New("the Hub returned an invalid or different skill version identity")
	}
	switch v.Status {
	case "draft", "published", "deprecated", "archived":
	default:
		return errors.New("the Hub returned an unknown skill version status")
	}
	return validateManifest(v.Files)
}

func readVersion(ctx context.Context, client hubClient, skillID, versionID string) (version, error) {
	var item version
	if !uuid.MatchString(skillID) || !uuid.MatchString(versionID) {
		return item, errors.New("skill_id and version_id must be canonical lowercase UUIDs")
	}
	if err := get(ctx, client, skillRoute(skillID, "versions", versionID), &item); err != nil {
		return item, err
	}
	if item.ID != versionID {
		return item, errors.New("the Hub returned a different skill version ID")
	}
	return item, item.validate(skillID)
}

func listVersions(ctx context.Context, client hubClient, skillID string) ([]version, error) {
	if !uuid.MatchString(skillID) {
		return nil, errors.New("skill_id must be a canonical lowercase UUID")
	}
	var result struct {
		Items []version `json:"items"`
		Total *int      `json:"totalCount"`
		Next  string    `json:"nextCursor"`
	}
	if err := get(ctx, client, skillRoute(skillID, "versions"), &result); err != nil {
		return nil, err
	}
	if result.Items == nil || !completeList(len(result.Items), result.Total, result.Next) {
		return nil, errors.New("the Hub did not return a complete version list; this endpoint cannot read another page")
	}
	ids, numbers := map[string]bool{}, map[string]bool{}
	for _, item := range result.Items {
		if err := item.validate(skillID); err != nil {
			return nil, err
		}
		if ids[item.ID] || numbers[item.Number] {
			return nil, errors.New("the Hub returned duplicate skill versions")
		}
		ids[item.ID], numbers[item.Number] = true, true
	}
	slices.SortFunc(result.Items, func(a, b version) int { return strings.Compare(a.Number, b.Number) })
	return result.Items, nil
}

func resolveVersion(ctx context.Context, client hubClient, skillID, constraint string) (version, error) {
	var item version
	if !uuid.MatchString(skillID) {
		return item, errors.New("skill_id must be a canonical lowercase UUID")
	}
	err := exchange(ctx, client, http.MethodGet, skillRoute(skillID, "resolve"), url.Values{"version": {constraint}}, nil, &item, http.StatusOK)
	if err != nil {
		return item, err
	}
	if item.Status != "published" && item.Status != "deprecated" {
		return item, errors.New("skill resolution did not return a published or deprecated version")
	}
	return item, item.validate(skillID)
}
