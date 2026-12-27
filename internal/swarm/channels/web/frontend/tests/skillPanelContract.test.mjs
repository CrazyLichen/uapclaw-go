import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

const read = (relative) => readFileSync(new URL(relative, import.meta.url), 'utf8');

const featureFlags = read('../src/featureFlags.ts');
const skillPanel = read('../src/components/SkillPanel/index.tsx');
const skillDetail = read('../src/components/SkillPanel/SkillDetailView.tsx');
const filesTab = read('../src/components/SkillPanel/useSkillFilesTab.tsx');
const skillGraph = read('../src/components/SkillGraphPanel/index.tsx');

test('skills UI keeps marketplace hidden and exposes only My Skills and Skill Graph', () => {
  assert.match(featureFlags, /export const FEATURE_SKILL_MARKET_UI = false;/);
  assert.match(skillPanel, /FEATURE_SKILL_MARKET_UI \? \[\{ value: 'marketplace'/);
  assert.match(skillPanel, /\{ value: 'my', label: t\('skills\.tabs\.mySkills'\) \}/);
  assert.match(skillPanel, /\{ value: 'graph' as const, label: t\('skills\.tabs\.skillGraph'\) \}/);
  assert.match(skillPanel, /setActiveTab\(FEATURE_SKILL_MARKET_UI \? 'marketplace' : 'my'\)/);
});

test('My Skills renders SkillPack group, pack tags, team skill tag and ordinary skills', () => {
  assert.match(skillPanel, /mySkillsFiltered\.filter\(\(s\) => s\.skill_type === 'skillpack'\)/);
  assert.match(skillPanel, /s\.skill_type !== 'skillpack'/);
  assert.match(skillPanel, /skill\.skill_type === 'swarm_skill'/);
  assert.match(skillPanel, /t\('skills\.skillTypes\.team'\)/);
  assert.match(skillPanel, /t\('skills\.skillPackTag'\)/);
  assert.match(skillPanel, /t\('skills\.memberCountSuffix', \{ count: skill\.member_count \}\)/);
  // 普通技能不写类型标签分支：仅 swarm/multimodal 有分支，skillpack 走 isPackage 标签
  assert.match(skillPanel, /if \(skill\.skill_type === 'swarm_skill'\)[\s\S]*?labelTags\.push\(t\('skills\.skillTypes\.team'\)\)/);
});

test('Skill detail exposes Content, Included Skills, Files and Version history', () => {
  assert.match(skillDetail, /detailTab: 'content' \| 'files' \| 'experience' \| 'members'/);
  assert.match(skillDetail, /testId: 'skill-panel-pack-members-tab'/);
  assert.match(skillDetail, /value: 'members' as const/);
  assert.match(skillDetail, /\{ value: 'files', label: t\('skills\.detail\.tabs\.filePreview'\) \}/);
  assert.match(skillDetail, /selectedSkill\.skillpack\?\.members/);
  assert.match(skillDetail, /data-testid="skill-panel-my-detail-versions-select"/);
  assert.match(skillPanel, /'skills\.versions\.list'/);
  assert.match(filesTab, /'skills\.files\.list'/);
  assert.match(filesTab, /'skills\.files\.get'/);
  assert.match(filesTab, /withSession\(\{ name: skillName \}\)/);
});

test('Skill Graph renders pack nodes, contains edges and pack detail properties', () => {
  assert.match(skillGraph, /payload\.graph\?\.pack_nodes/);
  assert.match(skillGraph, /payload\.graph\?\.pack_edges/);
  assert.match(skillGraph, /edge\.type === 'contains'/);
  assert.match(skillGraph, /node\.type === 'skill_pack'/);
  assert.match(skillGraph, /selectedNode\.properties\.member_ids/);
  assert.match(skillGraph, /selectedNode\.properties\.execution_narrative/);
});
