import {test} from '@playwright/test';
import {checkArtifactAppearance} from './artifact-appearance.mjs';
import {useEditorApp} from './editor-fixture.mjs';

test.use({browserName: 'webkit', launchOptions: {}});
useEditorApp();
test('HTML dashboards and embedded charts follow reader appearance in WebKit', checkArtifactAppearance);
