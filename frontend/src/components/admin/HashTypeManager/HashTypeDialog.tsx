import React, { useState, useEffect } from 'react';
import {
  Dialog,
  DialogTitle,
  DialogContent,
  DialogActions,
  TextField,
  Button,
  FormControlLabel,
  Checkbox,
  Box,
  Alert,
  Divider,
  Typography,
  FormControl,
  InputLabel,
  Select,
  MenuItem,
} from '@mui/material';
import { useTranslation } from 'react-i18next';
import {
  HashType,
  HashTypeCreateRequest,
  HashTypeUpdateRequest,
  JOHN_INPUT_KINDS,
} from '../../../types/hashType';

interface HashTypeDialogProps {
  open: boolean;
  onClose: () => void;
  onSave: (data: HashTypeCreateRequest | HashTypeUpdateRequest, id?: number) => Promise<void>;
  hashType?: HashType | null;
  existingIds?: number[];
}

const HashTypeDialog: React.FC<HashTypeDialogProps> = ({
  open,
  onClose,
  onSave,
  hashType,
  existingIds = [],
}) => {
  const { t } = useTranslation('admin');
  const [formData, setFormData] = useState({
    id: 0,
    name: '',
    description: '',
    example: '',
    slow: false,
    is_salted: false,
    is_enabled: true,
    needs_processing: false,
    processing_logic: '',
    john_format: '',
    john_opencl_format: '',
    hashcat_supported: true,
    john_input_kind: 'verbatim',
    john_min_version: '',
  });
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [loading, setLoading] = useState(false);

  const isEditMode = !!hashType;

  useEffect(() => {
    if (hashType) {
      setFormData({
        id: hashType.id,
        name: hashType.name,
        description: hashType.description || '',
        example: hashType.example || '',
        slow: hashType.slow,
        is_salted: hashType.is_salted,
        is_enabled: hashType.is_enabled,
        needs_processing: hashType.needs_processing,
        processing_logic: hashType.processing_logic || '',
        john_format: hashType.john_format || '',
        john_opencl_format: hashType.john_opencl_format || '',
        hashcat_supported: hashType.hashcat_supported ?? true,
        john_input_kind: hashType.john_input_kind || 'verbatim',
        john_min_version: hashType.john_min_version || '',
      });
    } else {
      setFormData({
        id: 0,
        name: '',
        description: '',
        example: '',
        slow: false,
        is_salted: false,
        is_enabled: true,
        needs_processing: false,
        processing_logic: '',
        john_format: '',
        john_opencl_format: '',
        hashcat_supported: true,
        john_input_kind: 'verbatim',
        john_min_version: '',
      });
    }
    setErrors({});
  }, [hashType, open]);

  const validate = (): boolean => {
    const newErrors: Record<string, string> = {};

    if (!isEditMode) {
      if (!formData.id || formData.id <= 0) {
        newErrors.id = t('hashTypes.validation.hashIdRequired') as string;
      } else if (existingIds.includes(formData.id)) {
        newErrors.id = t('hashTypes.validation.hashIdExists') as string;
      }
    }

    if (!formData.name.trim()) {
      newErrors.name = t('hashTypes.validation.nameRequired') as string;
    }

    setErrors(newErrors);
    return Object.keys(newErrors).length === 0;
  };

  const handleSubmit = async () => {
    if (!validate()) return;

    setLoading(true);
    try {
      // Shared payload. Every column is sent with the value currently in the
      // form (seeded from the edited hash type), so an edit round-trips the
      // real values instead of resetting is_enabled/needs_processing/
      // processing_logic — the previous hardcoded `is_enabled: true` + omitted
      // needs_processing/processing_logic silently wiped those on every save.
      const common = {
        name: formData.name,
        description: formData.description || null,
        example: formData.example || null,
        is_enabled: formData.is_enabled,
        slow: formData.slow,
        is_salted: formData.is_salted,
        needs_processing: formData.needs_processing,
        processing_logic: formData.processing_logic || null,
        john_format: formData.john_format || null,
        john_opencl_format: formData.john_opencl_format || null,
        hashcat_supported: formData.hashcat_supported,
        john_input_kind: formData.john_input_kind,
        john_min_version: formData.john_min_version || null,
      };
      if (isEditMode) {
        const updateData: HashTypeUpdateRequest = { ...common };
        await onSave(updateData, hashType.id);
      } else {
        const createData: HashTypeCreateRequest = { id: formData.id, ...common };
        await onSave(createData);
      }
      onClose();
    } catch (error) {
      console.error('Error saving hash type:', error);
    } finally {
      setLoading(false);
    }
  };

  // Offer the known John input kinds, plus the current value if it is something
  // else already stored, so the Select never renders an out-of-range value.
  const inputKindOptions = Array.from(
    new Set<string>([...JOHN_INPUT_KINDS, formData.john_input_kind].filter(Boolean) as string[])
  );

  return (
    <Dialog open={open} onClose={onClose} maxWidth="md" fullWidth>
      <DialogTitle>{isEditMode ? t('hashTypes.dialog.editTitle') : t('hashTypes.dialog.addTitle')}</DialogTitle>
      <DialogContent>
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2, mt: 2 }}>
          {!isEditMode && (
            <TextField
              label={t('hashTypes.dialog.hashIdLabel') as string}
              type="number"
              value={formData.id}
              onChange={(e) => setFormData({ ...formData, id: parseInt(e.target.value) || 0 })}
              error={!!errors.id}
              helperText={errors.id || t('hashTypes.dialog.hashIdHelper')}
              required
              fullWidth
            />
          )}

          <TextField
            label={t('hashTypes.dialog.nameLabel') as string}
            value={formData.name}
            onChange={(e) => setFormData({ ...formData, name: e.target.value })}
            error={!!errors.name}
            helperText={errors.name}
            required
            fullWidth
          />

          <TextField
            label={t('hashTypes.dialog.descriptionLabel') as string}
            value={formData.description}
            onChange={(e) => setFormData({ ...formData, description: e.target.value })}
            multiline
            rows={3}
            fullWidth
          />

          <TextField
            label={t('hashTypes.dialog.exampleLabel') as string}
            value={formData.example}
            onChange={(e) => setFormData({ ...formData, example: e.target.value })}
            multiline
            rows={2}
            fullWidth
            sx={{ '& .MuiInputBase-input': { fontFamily: 'monospace' } }}
            helperText={t('hashTypes.dialog.exampleHelper')}
          />

          <FormControlLabel
            control={
              <Checkbox
                checked={formData.slow}
                onChange={(e) => setFormData({ ...formData, slow: e.target.checked })}
              />
            }
            label={t('hashTypes.dialog.slowLabel') as string}
          />

          <FormControlLabel
            control={
              <Checkbox
                checked={formData.is_salted}
                onChange={(e) => setFormData({ ...formData, is_salted: e.target.checked })}
              />
            }
            label={t('hashTypes.dialog.saltedLabel') as string}
          />

          <FormControlLabel
            control={
              <Checkbox
                checked={formData.is_enabled}
                onChange={(e) => setFormData({ ...formData, is_enabled: e.target.checked })}
              />
            }
            label={t('hashTypes.dialog.enabledLabel') as string}
          />

          {formData.needs_processing && (
            <Alert severity="info">
              {t('hashTypes.dialog.processingInfo')}
            </Alert>
          )}

          <Divider sx={{ mt: 1 }} />
          <Box>
            <Typography variant="subtitle1" sx={{ fontWeight: 600 }}>
              {t('hashTypes.dialog.johnSectionTitle') as string}
            </Typography>
            <Typography variant="body2" color="text.secondary">
              {t('hashTypes.dialog.johnSectionHelper') as string}
            </Typography>
          </Box>

          <TextField
            label={t('hashTypes.dialog.johnFormatLabel') as string}
            value={formData.john_format}
            onChange={(e) => setFormData({ ...formData, john_format: e.target.value })}
            helperText={t('hashTypes.dialog.johnFormatHelper')}
            fullWidth
            sx={{ '& .MuiInputBase-input': { fontFamily: 'monospace' } }}
          />

          <TextField
            label={t('hashTypes.dialog.johnOpenclFormatLabel') as string}
            value={formData.john_opencl_format}
            onChange={(e) => setFormData({ ...formData, john_opencl_format: e.target.value })}
            helperText={t('hashTypes.dialog.johnOpenclFormatHelper')}
            fullWidth
            sx={{ '& .MuiInputBase-input': { fontFamily: 'monospace' } }}
          />

          <TextField
            label={t('hashTypes.dialog.johnMinVersionLabel') as string}
            value={formData.john_min_version}
            onChange={(e) => setFormData({ ...formData, john_min_version: e.target.value })}
            helperText={t('hashTypes.dialog.johnMinVersionHelper')}
            fullWidth
            sx={{ '& .MuiInputBase-input': { fontFamily: 'monospace' } }}
          />

          <FormControl fullWidth>
            <InputLabel id="john-input-kind-label">
              {t('hashTypes.dialog.johnInputKindLabel') as string}
            </InputLabel>
            <Select
              labelId="john-input-kind-label"
              label={t('hashTypes.dialog.johnInputKindLabel') as string}
              value={formData.john_input_kind}
              onChange={(e) => setFormData({ ...formData, john_input_kind: e.target.value })}
            >
              {inputKindOptions.map((kind) => (
                <MenuItem key={kind} value={kind}>
                  {t(`hashTypes.dialog.johnInputKinds.${kind}`, { defaultValue: kind }) as string}
                </MenuItem>
              ))}
            </Select>
          </FormControl>

          <FormControlLabel
            control={
              <Checkbox
                checked={formData.hashcat_supported}
                onChange={(e) => setFormData({ ...formData, hashcat_supported: e.target.checked })}
              />
            }
            label={t('hashTypes.dialog.hashcatSupportedLabel') as string}
          />
        </Box>
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose} disabled={loading}>
          {t('hashTypes.dialog.cancel')}
        </Button>
        <Button onClick={handleSubmit} variant="contained" disabled={loading}>
          {loading ? t('hashTypes.dialog.saving') : t('hashTypes.dialog.save')}
        </Button>
      </DialogActions>
    </Dialog>
  );
};

export default HashTypeDialog;