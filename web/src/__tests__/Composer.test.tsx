import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { Composer } from '../components/chat/Composer';

describe('Composer', () => {
  it('keeps the send label when writes lock the composer without a chat send', () => {
    render(<Composer onSend={() => {}} disabled />);
    expect(screen.getByRole('button', { name: '发送' })).toBeDisabled();
  });

  it('shows 发送中 only while a chat send is in flight', () => {
    render(<Composer onSend={() => {}} disabled sending />);
    expect(screen.getByRole('button', { name: '发送中' })).toBeDisabled();
  });
});
