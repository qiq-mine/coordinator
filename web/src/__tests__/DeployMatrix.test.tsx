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
    const capsule = screen.getByTestId('live-status-healthy');
    expect(capsule).toBeInTheDocument();
    expect(capsule.shadowRoot?.textContent).toContain('健康');
  });

  it('shows a missing credential as 未配置, not as a machine failure', () => {
    render(
      <DeployMatrix
        cells={[
          {
            project: 'portal',
            server: 'prod-01',
            os: 'linux',
            accessType: 'ssh',
            dir: '/srv/portal',
            tags: [],
            keepReleases: 3,
            version: 'unknown',
            status: 'unreachable',
            weakVerify: false,
            diskUsedPct: 0,
            serviceStatus: '',
            error: 'env var "DEMO_SSH_KEY" for credential is empty',
          },
        ]}
      />,
    );

    expect(screen.getByText('未配置')).toBeInTheDocument();
    expect(screen.getByText('凭据未配置（DEMO_SSH_KEY），无法探测这台机器')).toBeInTheDocument();
    expect(screen.getByText(/未配置凭据 1/)).toBeInTheDocument();
    expect(screen.getByText(/异常\/不可达 0/)).toBeInTheDocument();
    expect(screen.getByTestId('live-status-unknown').shadowRoot?.textContent).toContain('未知');
  });

  it('renders unhealthy, unreachable, and unknown capsules with text labels', () => {
    render(
      <DeployMatrix
        cells={[
          {
            project: 'billing',
            server: 'demo-a',
            os: 'linux',
            accessType: 'ssh',
            dir: '/srv/billing',
            tags: [],
            keepReleases: 3,
            version: 'v0.9.0',
            status: 'unhealthy',
            weakVerify: false,
            diskUsedPct: 40,
            serviceStatus: 'unknown',
          },
          {
            project: 'billing',
            server: 'demo-dead',
            os: 'linux',
            accessType: 'ssh',
            dir: '/srv/billing',
            tags: [],
            keepReleases: 3,
            version: 'unknown',
            status: 'unreachable',
            weakVerify: false,
            diskUsedPct: 0,
            serviceStatus: '',
          },
          {
            project: 'portal',
            server: 'demo-c',
            os: 'linux',
            accessType: 'ssh',
            dir: '/srv/portal',
            tags: [],
            keepReleases: 3,
            version: 'unknown',
            status: 'unknown',
            weakVerify: false,
            diskUsedPct: 0,
            serviceStatus: '',
          },
        ]}
      />,
    );

    expect(screen.getByTestId('live-status-unhealthy').shadowRoot?.textContent).toContain('异常');
    expect(screen.getByTestId('live-status-unreachable').shadowRoot?.textContent).toContain('不可达');
    expect(screen.getByTestId('live-status-unknown').shadowRoot?.textContent).toContain('未知');
  });
});
