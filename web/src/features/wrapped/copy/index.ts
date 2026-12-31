import { en } from './en';
import { ru } from './ru';
import type { ReviewCopy } from './types';
import { zh } from './zh';
import { zhTW } from './zhTW';

export const REVIEW_COPY = { en, zh, 'zh-TW': zhTW, ru } satisfies Record<string, ReviewCopy>;
export * from './types';
