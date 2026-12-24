import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { DeployMatrix } from '../components/board/DeployMatrix';

describe('DeployMatrix', () => {
  it('renders cell version, disk usage, and weakVerify badge', () => {
    render(
      <DeployMatrix
        cells={[
          {
            project: 'portal',
            server: 'gz-prod-1',
            os: 'linux',
            accessType: 'opencode',
            dir: '/srv/portal',
            tags: ['正式'],
            keepReleases: 3,
            version: 'v1.2.2',
            status: 'healthy',
            weakVerify: true,
            diskUsedPct: 45,
            serviceStatus: 'active',
          },
        ]}
      />,
    );

    expect(screen.getByText('portal')).toBeInTheDocument();
    expect(screen.getByText('gz-prod-1')).toBeInTheDocument();
    expect(screen.getByText('v1.2.2')).toBeInTheDocument();
    expect(screen.getByText('弱验证')).toBeInTheDocument();
    expect(screen.getByText('磁盘 45%')).toBeInTheDocument();
  });
});
