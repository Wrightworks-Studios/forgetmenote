// Archived originals are attachments even when their filename ends in .html.
export const isArtifact = path =>
  typeof path === 'string' && path.endsWith('.html') && !path.startsWith('assets/') && !path.startsWith('comments/');
export const isNote = path => typeof path === 'string' && (path.endsWith('.md') || isArtifact(path));
