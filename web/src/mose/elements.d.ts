import type { DetailedHTMLProps, HTMLAttributes } from 'react';

type MotionEl = DetailedHTMLProps<HTMLAttributes<HTMLElement>, HTMLElement> & {
  value?: string;
  pulse?: string;
  theme?: string;
  label?: string;
  options?: string;
  selected?: string;
  messages?: string;
  placeholder?: string;
  items?: string;
};

declare module 'react' {
  namespace JSX {
    interface IntrinsicElements {
      'motion-live-status': MotionEl;
      'motion-status-badge': MotionEl;
      'motion-toast-stack': MotionEl;
      'motion-filter-chip': MotionEl;
      'motion-release-track': MotionEl;
      'motion-search-field': MotionEl;
    }
  }
}
