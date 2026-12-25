package client

import (
	"context"
	"io"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// ListSkills lists the skills on the host. The name, the description and the
// license come from the author of the skill, so they are untrusted text.
func (c *Client) ListSkills(ctx context.Context) ([]api.Skill, error) {
	resp, err := c.api.ListSkillsWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Items, nil
}

// AddSkill adds a skill, or replaces it when p.Replace is set. files is a tar
// stream with the files of the skill, with SKILL.md in its top folder. The
// client reads files only once, so it sends no Idempotency-Key and does not
// send the request again.
func (c *Client) AddSkill(ctx context.Context, p api.AddSkillParams, files io.Reader) (*api.Skill, error) {
	resp, err := c.api.AddSkillWithBodyWithResponse(ctx, &p, "application/x-tar", files)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// DeleteSkill removes a skill. workspace is the project folder for the scope
// api.SkillScopeProject, else "".
func (c *Client) DeleteSkill(ctx context.Context, name string, scope api.SkillScope, workspace string) error {
	p := &api.DeleteSkillParams{Scope: &scope}
	if workspace != "" {
		p.Workspace = &workspace
	}
	resp, err := c.api.DeleteSkillWithResponse(ctx, name, p)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}
