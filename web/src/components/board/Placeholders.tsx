export function Placeholders({ section }: { section: 'suggestions' | 'reviews' }) {
  if (section === 'suggestions') {
    return (
      <div className="claude-card p-4 text-xs text-[var(--text-muted)]">
        <div className="font-medium text-[var(--text-ink)]">维护建议（第一阶段 B 启用）</div>
        <p className="mt-1">M11 定时巡检启用后，这里将汇总异常节点的排查证据与旧版本目录清理建议。</p>
      </div>
    );
  }
  return (
    <div className="claude-card p-4 text-xs text-[var(--text-muted)]">
      <div className="font-medium text-[var(--text-ink)]">待评审 issue / MR（第二阶段启用）</div>
      <p className="mt-1">第二阶段接入 GitLab 评审智能体后，将在此展示需求完整性与风险评审结果。</p>
    </div>
  );
}
